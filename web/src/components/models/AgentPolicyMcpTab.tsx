// web/src/components/models/AgentPolicyMcpTab.tsx
import { createEffect, createMemo, createSignal, For, onMount, Show } from "solid-js";
import {
  Check,
  ChevronRight,
  Shield,
  ShieldAlert,
  ShieldCheck,
  ShieldOff,
} from "lucide-solid";
import { t } from "../../i18n";
import {
  activeHighRiskExemptions,
  appSettings,
  approvalGrants,
  approvalPolicy,
  configuredHighRiskExemptions,
  errorMessageOf,
  fetchGlobalConfig,
  projectGrants,
  resolveEffectivePermissionSummary,
  setApprovalMode,
  setApprovalTimeout,
  updateToolPermissionRule,
  workspace,
  type ApprovalMode,
} from "../../store/workspace";
import DeferredList from "../approval/DeferredList";
import { AgyApprovalHookControls } from "../settings/AgyApprovalHookControls";
import { ApprovalAuditGrantsSection } from "../settings/ApprovalAuditGrantsSection";
import { GlobalPermissionRulesSection } from "../settings/GlobalPermissionRulesSection";
import { HighRiskExemptionsSection } from "../settings/HighRiskExemptionsSection";
import { ProjectGrantsSection } from "../settings/ProjectGrantsSection";
import {
  HelpTip,
  SegmentedPills,
  SettingGroup,
  SettingRow,
} from "../settings/setting-controls";

interface PresetCardOption {
  id: ApprovalMode;
  labelKey:
    | "approval.modeAutoLabel"
    | "approval.modeSmartLabel"
    | "approval.modeManualLabel"
    | "approval.modeTrustedLabel"
    | "approval.modeUnattendedLabel";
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

const PRESET_OPTIONS: PresetCardOption[] = [
  {
    id: "auto",
    labelKey: "approval.modeAutoLabel",
    briefKey: "approval.modeAutoBrief",
    descKey: "approval.modeAutoDesc",
    badgeKey: "approval.modeAutoBadge",
  },
  {
    id: "trusted",
    labelKey: "approval.modeTrustedLabel",
    briefKey: "approval.modeTrustedBrief",
    descKey: "approval.modeTrustedDesc",
    badgeKey: "approval.modeTrustedBadge",
  },
  {
    id: "manual",
    labelKey: "approval.modeManualLabel",
    briefKey: "approval.modeManualBrief",
    descKey: "approval.modeManualDesc",
  },
  {
    id: "unattended",
    labelKey: "approval.modeUnattendedLabel",
    briefKey: "approval.modeUnattendedBrief",
    descKey: "approval.modeUnattendedDesc",
    badgeKey: "approval.modeUnattendedBadge",
  },
];

function normalizePresetMode(mode: ApprovalMode): ApprovalMode {
  if (mode === "smart") return "auto";
  return mode;
}

function renderPresetIcon(mode: ApprovalMode, size = 15) {
  if (mode === "trusted" || mode === "unattended") return <ShieldOff size={size} class="shrink-0" />;
  if (mode === "auto") return <ShieldCheck size={size} class="shrink-0" />;
  if (mode === "smart") return <Shield size={size} class="shrink-0" />;
  return <ShieldAlert size={size} class="shrink-0" />;
}

export default function AgentPolicyMcpTab() {
  const [feedback, setFeedback] = createSignal<{ ok: boolean; text: string } | null>(null);
  const [timeoutInput, setTimeoutInput] = createSignal(
    String(approvalPolicy().approvalTimeoutSeconds || 600)
  );
  const [timeoutError, setTimeoutError] = createSignal("");
  const [exemptionsOpen, setExemptionsOpen] = createSignal(
    configuredHighRiskExemptions(approvalPolicy()).length > 0
  );
  const [devGrantsOpen, setDevGrantsOpen] = createSignal(projectGrants().length > 0);

  createEffect(() => {
    setTimeoutInput(String(approvalPolicy().approvalTimeoutSeconds || 600));
    setTimeoutError("");
  });
  createEffect(() => {
    if (configuredHighRiskExemptions(approvalPolicy()).length > 0) setExemptionsOpen(true);
  });
  createEffect(() => {
    if (projectGrants().length > 0) setDevGrantsOpen(true);
  });

  onMount(async () => {
    try {
      await fetchGlobalConfig();
    } catch {
      /* ignore */
    }
  });

  const currentMode = (): ApprovalMode => appSettings.approvalMode || "auto";
  const configuredExemptCount = () => configuredHighRiskExemptions(approvalPolicy()).length;
  const effectiveTimeoutSeconds = () => approvalPolicy().approvalTimeoutSeconds || 600;

  const commitTimeoutInput = () => {
    const n = Number(timeoutInput().trim());
    if (!Number.isFinite(n) || !Number.isInteger(n) || n < 60 || n > 3600) {
      setTimeoutError(t("approval.timeoutRangeError"));
      setTimeoutInput(String(effectiveTimeoutSeconds()));
      return;
    }
    setTimeoutError("");
    if (n === effectiveTimeoutSeconds()) return;
    void setApprovalTimeout(n)
      .then(() => showSavedFeedback(true, t("models.policyUpdated")))
      .catch((err) => showSavedFeedback(false, errorMessageOf(err, t("common.error"))));
  };

  const effective = createMemo(() =>
    resolveEffectivePermissionSummary(
      currentMode(),
      workspace.globalConfig?.permission,
      approvalPolicy()
    )
  );

  const showSavedFeedback = (ok: boolean, text: string) => {
    setFeedback({ ok, text });
    setTimeout(() => {
      if (feedback()?.text === text) setFeedback(null);
    }, 2200);
  };

  const onSelectPreset = async (mode: ApprovalMode) => {
    try {
      await setApprovalMode(mode);
      showSavedFeedback(true, t("models.policyUpdated"));
    } catch (err: any) {
      showSavedFeedback(false, err?.message || t("models.policyUpdateFailed"));
    }
  };

  const onChangeToolRule = async (
    tool: "edit" | "webfetch" | "bash",
    val: "allow" | "smart" | "ask"
  ) => {
    try {
      await updateToolPermissionRule(tool, val);
      showSavedFeedback(true, t("models.policyUpdated"));
    } catch (err: any) {
      showSavedFeedback(false, err?.message || t("models.policyUpdateFailed"));
    }
  };

  return (
    <div class="flex-1 overflow-y-auto p-6 sm:p-8">
      <div class="mx-auto w-full max-w-4xl space-y-6">
        {/* Page Header */}
        <div class="flex items-center gap-3 rounded-2xl border border-[var(--border-subtle)] bg-[var(--bg-elevated)]/50 px-4 py-3">
          <div class="flex h-8 w-8 shrink-0 items-center justify-center rounded-xl bg-[var(--accent-surface)] text-[var(--accent-primary)]">
            <ShieldCheck size={16} />
          </div>
          <div class="flex items-center gap-2 min-w-0">
            <h3 class="text-[13px] font-semibold text-[var(--text-primary)] truncate">
              {t("approval.pageTitle")}
            </h3>
            <HelpTip text={t("approval.pageSubtitle")} />
          </div>
        </div>

        {/* 1. Approval Mode Preset */}
        <div class="space-y-2.5">
          <div class="flex items-center justify-between gap-2 px-1">
            <div class="flex items-center gap-2 min-w-0">
              <h4 class="text-[13px] font-semibold text-[var(--text-primary)] truncate">
                {t("approval.presetSectionTitle")}
              </h4>
              <HelpTip text={t("approval.presetSectionDesc")} />
            </div>
            <Show
              when={activeHighRiskExemptions(approvalPolicy()).length > 0}
              fallback={
                <span class="shrink-0 rounded-md bg-[var(--warn-surface)] border border-[var(--warn-border)] px-2 py-0.5 text-[11px] font-medium text-[var(--warn-text)]">
                  {t("approval.modeMenuBadge")}
                </span>
              }
            >
              <span class="shrink-0 rounded-md bg-[var(--danger-surface)] border border-[var(--danger-border)] px-2 py-0.5 text-[11px] font-medium text-[var(--danger-text)]">
                {t("approval.highRiskExemptionsActiveBadge", {
                  count: activeHighRiskExemptions(approvalPolicy()).length,
                })}
              </span>
            </Show>
          </div>

          <div class="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <For each={PRESET_OPTIONS}>
              {(opt) => {
                const isSelected = () => normalizePresetMode(currentMode()) === opt.id;
                return (
                  <button
                    type="button"
                    onClick={() => void onSelectPreset(opt.id)}
                    class={`flex items-start justify-between gap-2 rounded-2xl border px-4 py-3 text-left transition-colors cursor-pointer ${
                      isSelected()
                        ? "border-[var(--accent-border)] bg-[var(--accent-surface)]/45"
                        : "border-[var(--border-subtle)] bg-[var(--bg-elevated)]/40 hover:border-[var(--border-strong)]"
                    }`}
                  >
                    <div class="flex items-start gap-2.5 min-w-0 flex-1">
                      <span
                        class={`mt-0.5 flex h-7 w-7 shrink-0 items-center justify-center rounded-lg ${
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
                        {renderPresetIcon(opt.id, 14)}
                      </span>
                      <div class="min-w-0 flex-1">
                        <div class="flex items-center gap-1.5 min-w-0">
                          <span class="truncate text-[13px] font-semibold text-[var(--text-primary)]">
                            {t(opt.labelKey)}
                          </span>
                          <HelpTip text={t(opt.descKey)} />
                        </div>
                        <p class="mt-0.5 text-[11.5px] leading-snug text-[var(--text-muted)]">
                          {t(opt.briefKey)}
                        </p>
                      </div>
                    </div>

                    <div class="flex items-center gap-1.5 shrink-0 pt-0.5">
                      <Show when={opt.badgeKey}>
                        <span
                          class={`rounded px-1.5 py-0.5 text-[11px] font-medium ${
                            opt.id === "trusted" || opt.id === "unattended"
                              ? "bg-[var(--danger-surface)] text-[var(--danger-text)] border border-[var(--danger-border)]"
                              : "bg-[var(--ok-surface)] text-[var(--ok-text)] border border-[var(--ok-border)]"
                          }`}
                        >
                          {t(opt.badgeKey!)}
                        </span>
                      </Show>
                      <Show when={isSelected()}>
                        <Check size={14} class="text-[var(--accent-primary)] shrink-0" />
                      </Show>
                    </div>
                  </button>
                );
              }}
            </For>
          </div>
          <Show when={currentMode() === "smart"}>
            <p class="rounded-xl border border-[var(--warn-border)] bg-[var(--warn-surface)]/70 px-3.5 py-2 text-[11.5px] text-[var(--warn-text)]">
              {t("approval.smartModeLegacyNotice")}
            </p>
          </Show>
        </div>

        {/* 2. Per-Tool Fine-Grained Rules */}
        <SettingGroup
          title={t("approval.toolRulesSectionTitle")}
          tip={t("approval.toolRulesSectionDesc")}
        >
          <SettingRow
            label={t("models.fileEdits")}
            tip={t("models.fileEditsHint")}
          >
            <SegmentedPills<"allow" | "ask">
              value={effective().edit}
              options={[
                { id: "allow", label: () => t("models.autoAllow") },
                { id: "ask", label: () => t("models.ask") },
              ]}
              onChange={(m) => void onChangeToolRule("edit", m)}
            />
          </SettingRow>

          <SettingRow
            label={t("models.shellCommands")}
            tip={t("models.shellCommandsHint")}
          >
            <SegmentedPills<"allow" | "smart" | "ask">
              value={effective().bash}
              options={[
                { id: "allow", label: () => t("approval.shellAllowNormal") },
                { id: "smart", label: () => t("approval.shellAllowSafeOnly") },
                { id: "ask", label: () => t("models.ask") },
              ]}
              onChange={(m) => void onChangeToolRule("bash", m)}
            />
          </SettingRow>

          <SettingRow
            label={t("models.webFetch")}
            tip={t("models.webFetchHint")}
          >
            <SegmentedPills<"allow" | "ask">
              value={effective().webfetch}
              options={[
                { id: "allow", label: () => t("models.autoAllow") },
                { id: "ask", label: () => t("models.ask") },
              ]}
              onChange={(m) => void onChangeToolRule("webfetch", m)}
            />
          </SettingRow>

          <SettingRow label={t("approval.timeoutLabel")} tip={t("approval.timeoutHint")}>
            <div class="flex items-center gap-2">
              <input
                type="number"
                min="60"
                max="3600"
                value={timeoutInput()}
                onInput={(e) => {
                  setTimeoutInput(e.currentTarget.value);
                  setTimeoutError("");
                }}
                onKeyDown={(e) => {
                  if (e.key === "Enter") {
                    e.preventDefault();
                    commitTimeoutInput();
                  }
                }}
                onBlur={() => commitTimeoutInput()}
                class="w-24 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2 py-1 text-[12px]"
              />
              <span class="text-[11.5px] text-[var(--text-muted)]">s</span>
            </div>
          </SettingRow>
          <Show when={timeoutError()}>
            <div class="px-5 pb-2 text-[11.5px] text-[var(--danger-text)]">{timeoutError()}</div>
          </Show>
          <Show when={effectiveTimeoutSeconds() > 580}>
            <div class="px-5 pb-3 text-[11px] leading-snug text-[var(--text-muted)]">
              {t("approval.timeoutCliCapHint")}
            </div>
          </Show>
        </SettingGroup>

        <GlobalPermissionRulesSection onFeedback={showSavedFeedback} />

        {/* 3. High-Risk Command Exemptions (collapsed when none configured) */}
        <details
          class="group/exempt rounded-2xl border border-[var(--border-subtle)] bg-[var(--bg-elevated)]/25 p-4"
          open={exemptionsOpen()}
          onToggle={(e) => setExemptionsOpen(e.currentTarget.open)}
        >
          <summary class="flex cursor-pointer list-none items-center justify-between gap-2 text-[13px] font-semibold text-[var(--text-secondary)] hover:text-[var(--text-primary)] [&::-webkit-details-marker]:hidden">
            <span class="flex items-center gap-2">
              <ChevronRight size={15} class="transition-transform group-open/exempt:rotate-90" />
              <span>{t("approval.highRiskExemptionsTitle")}</span>
            </span>
            <Show
              when={configuredExemptCount() > 0}
              fallback={
                <span class="text-[11.5px] font-normal text-[var(--text-muted)]">
                  {t("approval.highRiskExemptionsCollapsedHint")}
                </span>
              }
            >
              <span class="rounded-md border border-[var(--danger-border)] bg-[var(--danger-surface)] px-2 py-0.5 text-[11px] font-medium text-[var(--danger-text)]">
                {t("approval.highRiskExemptionsActiveBadge", { count: configuredExemptCount() })}
              </span>
            </Show>
          </summary>
          <div class="mt-4">
            <HighRiskExemptionsSection onFeedback={showSavedFeedback} />
          </div>
        </details>

        {/* 4. Scoped Development Project Grants (collapsed when empty) */}
        <details
          class="group/dev rounded-2xl border border-[var(--border-subtle)] bg-[var(--bg-elevated)]/25 p-4"
          open={devGrantsOpen()}
          onToggle={(e) => setDevGrantsOpen(e.currentTarget.open)}
        >
          <summary class="flex cursor-pointer list-none items-center justify-between gap-2 text-[13px] font-semibold text-[var(--text-secondary)] hover:text-[var(--text-primary)] [&::-webkit-details-marker]:hidden">
            <span class="flex items-center gap-2">
              <ChevronRight size={15} class="transition-transform group-open/dev:rotate-90" />
              <span>{t("approval.developmentTitle")}</span>
            </span>
            <Show when={projectGrants().length > 0}>
              <span class="rounded-md bg-[var(--accent-surface)] px-2 py-0.5 text-[11px] font-medium text-[var(--accent-primary)]">
                {projectGrants().length}
              </span>
            </Show>
          </summary>
          <div class="mt-4">
            <ProjectGrantsSection />
          </div>
        </details>

        <DeferredList />

        <Show when={feedback()}>
          <div
            class={`rounded-xl border px-3.5 py-2 text-[12px] ${
              feedback()!.ok
                ? "border-[var(--ok-border)] bg-[var(--ok-surface)] text-[var(--ok-text)]"
                : "border-[var(--danger-border)] bg-[var(--danger-surface)] text-[var(--danger-text)]"
            }`}
          >
            {feedback()!.text}
          </div>
        </Show>

        {/* 4. Collapsible Advanced Section: Antigravity Hook & Approval Audit / Session Grants */}
        <details
          class="group/adv rounded-2xl border border-[var(--border-subtle)] bg-[var(--bg-elevated)]/25 p-4"
          open={approvalGrants().length > 0}
        >
          <summary class="flex cursor-pointer list-none items-center gap-2 text-[13px] font-semibold text-[var(--text-secondary)] hover:text-[var(--text-primary)] [&::-webkit-details-marker]:hidden">
            <ChevronRight size={15} class="transition-transform group-open/adv:rotate-90" />
            <span>{t("approval.advancedHookAndAuditTitle")}</span>
          </summary>
          <div class="mt-4 space-y-6">
            <AgyApprovalHookControls />
            <ApprovalAuditGrantsSection />
          </div>
        </details>
      </div>
    </div>
  );
}
