// web/src/components/timeline/ApprovalModePill.tsx
import { createEffect, createSignal, For, onCleanup, Show } from "solid-js";
import { Presence } from "../motion/Presence";
import {
  Check,
  ChevronDown,
  Shield,
  ShieldAlert,
  ShieldCheck,
  ShieldOff,
  SlidersHorizontal,
} from "lucide-solid";
import {
  activeHighRiskExemptions,
  appSettings,
  approvalPolicy,
  openProviderModal,
  setApprovalMode,
  unattendedGapFor,
  type ApprovalMode,
} from "../../store/workspace";
import { t } from "../../i18n";
import { HelpTip } from "../settings/setting-controls";

interface ApprovalModeOption {
  id: ApprovalMode;
  labelKey:
    | "approval.modeAutoLabel"
    | "approval.modeSmartLabel"
    | "approval.modeManualLabel"
    | "approval.modeTrustedLabel"
    | "approval.modeUnattendedLabel";
  shortKey:
    | "approval.modeAutoShort"
    | "approval.modeSmartShort"
    | "approval.modeManualShort"
    | "approval.modeTrustedShort"
    | "approval.modeUnattendedShort";
  briefKey:
    | "approval.modeAutoBrief"
    | "approval.modeSmartBrief"
    | "approval.modeManualBrief"
    | "approval.modeTrustedBrief"
    | "approval.modeUnattendedBrief";
  descKey:
    | "approval.modeAutoDesc"
    | "approval.modeSmartDesc"
    | "approval.modeManualDesc"
    | "approval.modeTrustedDesc"
    | "approval.modeUnattendedDesc";
  badgeKey?: "approval.modeAutoBadge" | "approval.modeTrustedBadge" | "approval.modeUnattendedBadge";
}

const MODE_OPTIONS: ApprovalModeOption[] = [
  {
    id: "auto",
    labelKey: "approval.modeAutoLabel",
    shortKey: "approval.modeAutoShort",
    briefKey: "approval.modeAutoBrief",
    descKey: "approval.modeAutoDesc",
    badgeKey: "approval.modeAutoBadge",
  },
  {
    id: "trusted",
    labelKey: "approval.modeTrustedLabel",
    shortKey: "approval.modeTrustedShort",
    briefKey: "approval.modeTrustedBrief",
    descKey: "approval.modeTrustedDesc",
    badgeKey: "approval.modeTrustedBadge",
  },
  {
    id: "manual",
    labelKey: "approval.modeManualLabel",
    shortKey: "approval.modeManualShort",
    briefKey: "approval.modeManualBrief",
    descKey: "approval.modeManualDesc",
  },
  {
    id: "unattended",
    labelKey: "approval.modeUnattendedLabel",
    shortKey: "approval.modeUnattendedShort",
    briefKey: "approval.modeUnattendedBrief",
    descKey: "approval.modeUnattendedDesc",
    badgeKey: "approval.modeUnattendedBadge",
  },
];

function normalizeDisplayMode(mode: ApprovalMode): ApprovalMode {
  if (mode === "smart") return "auto";
  return mode;
}

function renderModeIcon(mode: ApprovalMode, size = 12.5) {
  if (mode === "trusted" || mode === "unattended") return <ShieldOff size={size} class="shrink-0" />;
  if (mode === "auto") return <ShieldCheck size={size} class="shrink-0" />;
  if (mode === "smart") return <Shield size={size} class="shrink-0" />;
  return <ShieldAlert size={size} class="shrink-0" />;
}

export default function ApprovalModePill(props: {
  runtime: string;
  sandboxMode: "local" | "worktree";
}) {
  const [open, setOpen] = createSignal(false);
  let buttonRef: HTMLButtonElement | undefined;
  let menuRef: HTMLDivElement | undefined;

  const currentMode = (): ApprovalMode => appSettings.approvalMode || "auto";

  const currentShortLabel = () => {
    const mode = currentMode();
    if (mode === "auto") return t("approval.modeAutoShort");
    if (mode === "smart") return t("approval.modeSmartShort");
    if (mode === "trusted") return t("approval.modeTrustedShort");
    if (mode === "unattended") return t("approval.modeUnattendedShort");
    return t("approval.modeManualShort");
  };

  const activeExemptCount = () => activeHighRiskExemptions(approvalPolicy()).length;
  const isDefaultAuto = () => currentMode() === "auto" && activeExemptCount() === 0;

  // Unattended is a global mode, but it only takes effect for sandboxed runtimes
  // in an isolated worktree; say so on the pill instead of silently asking.
  const unattendedGap = () => unattendedGapFor(props.runtime, props.sandboxMode);
  const unattendedGapText = () => {
    const gap = unattendedGap();
    if (gap === "runtime") return t("approval.unattendedRuntimeUnsupported");
    if (gap === "isolation") return t("approval.unattendedNotIsolated");
    return "";
  };
  const pillTitle = () => {
    if (unattendedGapText()) return unattendedGapText();
    const base = t("approval.modeTooltip", { mode: currentShortLabel() });
    if (activeExemptCount() > 0) {
      return `${base} · ${t("approval.highRiskExemptionsActiveBadge", { count: activeExemptCount() })}`;
    }
    return base;
  };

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
    const handleKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setOpen(false);
    };
    window.addEventListener("pointerdown", handleClick);
    window.addEventListener("keydown", handleKey);
    onCleanup(() => {
      window.removeEventListener("pointerdown", handleClick);
      window.removeEventListener("keydown", handleKey);
    });
  });

  const onSelect = (mode: ApprovalMode) => {
    void setApprovalMode(mode).catch((err) => {
      console.warn("Failed to set approval mode:", err);
    });
    setOpen(false);
  };

  return (
    <div class="relative inline-block shrink-0 select-none">
      <button
        ref={buttonRef}
        type="button"
        data-composer-compact-approval={isDefaultAuto() ? "" : undefined}
        onClick={() => setOpen((v) => !v)}
        class={`inline-flex h-7 shrink-0 items-center justify-center whitespace-nowrap rounded-lg transition-colors cursor-pointer ${
          isDefaultAuto() ? "w-7" : "gap-1 px-2 text-[12px] font-medium leading-none"
        } ${
          open()
            ? "bg-[var(--accent-surface)] text-[var(--accent-primary)]"
            : currentMode() === "trusted" || currentMode() === "unattended" || activeExemptCount() > 0
              ? "bg-[var(--danger-surface)] text-[var(--danger-text)] border border-[var(--danger-border)] hover:brightness-105"
              : currentMode() === "manual"
              ? "bg-[var(--warn-surface)] text-[var(--warn-text)] border border-[var(--warn-border)] hover:brightness-105"
              : currentMode() === "auto"
                ? "text-[var(--ok-text)] hover:bg-[var(--bg-hover)]"
                : "text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
        }`}
        title={pillTitle()}
        aria-label={pillTitle()}
      >
        <span
          class={`inline-flex shrink-0 ${
            currentMode() === "trusted" || currentMode() === "unattended" || activeExemptCount() > 0
              ? "text-[var(--danger-text)]"
              : currentMode() === "manual"
              ? "text-[var(--warn-text)]"
              : currentMode() === "auto"
                ? "text-[var(--ok-text)]"
                : "text-[var(--accent-primary)]"
          }`}
        >
          {activeExemptCount() > 0 ? <ShieldOff size={12.5} class="shrink-0" /> : renderModeIcon(currentMode(), isDefaultAuto() ? 15 : 12.5)}
        </span>
        <Show when={!isDefaultAuto()}>
          <span>{currentShortLabel()}</span>
          <Show when={activeExemptCount() > 0}>
            <span
              data-composer-wide-pill=""
              class="shrink-0 rounded bg-[var(--danger-text)]/15 px-1 text-[10.5px] font-semibold leading-4 text-[var(--danger-text)]"
            >
              {t("approval.highRiskExemptionsPillShort", { count: activeExemptCount() })}
            </span>
          </Show>
          <Show when={unattendedGap()}>
            <span
              data-composer-wide-pill=""
              class="shrink-0 rounded bg-[var(--warn-surface)] border border-[var(--warn-border)] px-1 text-[10.5px] font-medium leading-4 text-[var(--warn-text)]"
            >
              {t("approval.unattendedInactive")}
            </span>
          </Show>
          <ChevronDown
            size={10.5}
            class={`shrink-0 opacity-75 transition-transform duration-200 ${
              open() ? "rotate-180" : ""
            }`}
          />
        </Show>
      </button>

      <Presence when={open()}>
        {(state) => (
        <div
          ref={menuRef}
          data-state={state()}
          style={{ "--hoxi-origin": "bottom right" }}
          class="hoxi-popover absolute bottom-full right-0 mb-2 w-[296px] rounded-2xl border border-[var(--border-strong)] bg-[var(--bg-elevated)] p-1.5 z-50"
        >
          <div class="px-2.5 py-1.5 flex items-center justify-between border-b border-[var(--border-subtle)] mb-1">
            <span class="text-[11px] font-semibold uppercase tracking-wider text-[var(--text-faint)]">
              {t("approval.modeMenuTitle")}
            </span>
            <Show
              when={activeExemptCount() > 0}
              fallback={
                <span class="rounded-md bg-[var(--warn-surface)] border border-[var(--warn-border)] px-1.5 py-0.5 text-[11px] font-medium text-[var(--warn-text)]">
                  {t("approval.modeMenuBadge")}
                </span>
              }
            >
              <span class="rounded-md bg-[var(--danger-surface)] border border-[var(--danger-border)] px-1.5 py-0.5 text-[11px] font-medium text-[var(--danger-text)]">
                {t("approval.highRiskExemptionsActiveBadge", { count: activeExemptCount() })}
              </span>
            </Show>
          </div>

          <Show when={unattendedGap()}>
            <p class="mx-1 mb-1 rounded-lg border border-[var(--warn-border)] bg-[var(--warn-surface)] px-2 py-1.5 text-[11px] leading-snug text-[var(--warn-text)]">
              {unattendedGapText()}
            </p>
          </Show>
          <Show when={currentMode() === "smart"}>
            <p class="mx-1 mb-1 rounded-lg border border-[var(--warn-border)] bg-[var(--warn-surface)] px-2 py-1.5 text-[11px] leading-snug text-[var(--warn-text)]">
              {t("approval.smartModeLegacyNotice")}
            </p>
          </Show>

          <div class="space-y-1">
            <For each={MODE_OPTIONS}>
              {(opt) => {
                const isSelected = () => normalizeDisplayMode(currentMode()) === opt.id;
                return (
                  <button
                    type="button"
                    onClick={() => onSelect(opt.id)}
                    class={`w-full flex items-start gap-2.5 rounded-xl px-2.5 py-2 text-left transition-colors cursor-pointer ${
                      isSelected()
                        ? "bg-[var(--accent-surface)] text-[var(--text-primary)]"
                        : "text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
                    }`}
                  >
                    <div
                      class={`mt-0.5 p-1 rounded-lg shrink-0 ${
                        isSelected()
                          ? opt.id === "trusted" || opt.id === "unattended"
                            ? "bg-[var(--danger-text)] text-white"
                            : opt.id === "manual"
                            ? "bg-[var(--warn-text)] text-white"
                            : opt.id === "auto"
                              ? "bg-[var(--ok-text)] text-white"
                              : "bg-[var(--accent-primary)] text-[var(--accent-foreground)]"
                          : "bg-[var(--bg-inset)] text-[var(--text-muted)]"
                      }`}
                    >
                      {renderModeIcon(opt.id, 12)}
                    </div>

                    <div class="flex-1 min-w-0">
                      <div class="flex items-center justify-between gap-1.5">
                        <div class="flex items-center gap-1 min-w-0">
                          <span
                            class={`truncate text-[12px] font-medium ${
                              isSelected()
                                ? "text-[var(--text-primary)] font-semibold"
                                : ""
                            }`}
                          >
                            {t(opt.labelKey)}
                          </span>
                          <HelpTip size={12} text={t(opt.descKey)} />
                        </div>
                        <Show when={opt.badgeKey}>
                          <span
                            class={`shrink-0 rounded px-1.5 py-[1px] text-[10.5px] font-medium ${
                              opt.id === "trusted" || opt.id === "unattended"
                                ? "bg-[var(--danger-surface)] text-[var(--danger-text)] border border-[var(--danger-border)]"
                                : "bg-[var(--ok-surface)] text-[var(--ok-text)] border border-[var(--ok-border)]"
                            }`}
                          >
                            {t(opt.badgeKey!)}
                          </span>
                        </Show>
                      </div>
                      <p class="mt-0.5 text-[11px] leading-snug text-[var(--text-muted)]">
                        {t(opt.briefKey)}
                      </p>
                    </div>

                    <Show when={isSelected()}>
                      <Check
                        size={14}
                        class="shrink-0 text-[var(--accent-primary)] mt-1"
                      />
                    </Show>
                  </button>
                );
              }}
            </For>
          </div>

          <div class="mt-1 pt-1 border-t border-[var(--border-subtle)]">
            <button
              type="button"
              onClick={() => {
                setOpen(false);
                openProviderModal("policy");
              }}
              class="w-full flex items-center gap-2 rounded-xl px-2.5 py-1.5 text-[12px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
            >
              <SlidersHorizontal size={12} class="text-[var(--accent-primary)] shrink-0" />
              <span class="truncate">{t("approval.openPolicySettings")}</span>
            </button>
          </div>
        </div>
        )}
      </Presence>
    </div>
  );
}
