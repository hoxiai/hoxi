// web/src/components/settings/HighRiskExemptionsSection.tsx
import { createMemo, createSignal, For, Show } from "solid-js";
import { AlertTriangle, RotateCcw, ShieldAlert, ShieldOff } from "lucide-solid";
import { t } from "../../i18n";
import {
  activeHighRiskExemptions,
  approvalPolicy,
  clearHighRiskExemptions,
  configuredHighRiskExemptions,
  errorMessageOf,
  toggleHighRiskExemption,
  type ApprovalMode,
  type HighRiskExemption,
} from "../../store/workspace";
import { confirmAction } from "./confirm-dialog";
import { SettingGroup, ToggleSwitch } from "./setting-controls";

interface HighRiskExemptionItemMeta {
  id: HighRiskExemption;
  labelKey:
    | "approval.highRiskEnvSecretsLabel"
    | "approval.highRiskSystemCredentialsLabel"
    | "approval.highRiskCredentialEgressLabel"
    | "approval.highRiskPublishDeployLabel"
    | "approval.highRiskGitForcePushLabel"
    | "approval.highRiskPrivilegeSystemLabel"
    | "approval.highRiskProcessControlLabel"
    | "approval.highRiskDestructiveDeleteLabel"
    | "approval.highRiskDynamicExecLabel";
  scopeKey:
    | "approval.highRiskEnvSecretsScope"
    | "approval.highRiskSystemCredentialsScope"
    | "approval.highRiskCredentialEgressScope"
    | "approval.highRiskPublishDeployScope"
    | "approval.highRiskGitForcePushScope"
    | "approval.highRiskPrivilegeSystemScope"
    | "approval.highRiskProcessControlScope"
    | "approval.highRiskDestructiveDeleteScope"
    | "approval.highRiskDynamicExecScope";
  riskKey:
    | "approval.highRiskEnvSecretsRisk"
    | "approval.highRiskSystemCredentialsRisk"
    | "approval.highRiskCredentialEgressRisk"
    | "approval.highRiskPublishDeployRisk"
    | "approval.highRiskGitForcePushRisk"
    | "approval.highRiskPrivilegeSystemRisk"
    | "approval.highRiskProcessControlRisk"
    | "approval.highRiskDestructiveDeleteRisk"
    | "approval.highRiskDynamicExecRisk";
}

const EXEMPTION_ITEMS: HighRiskExemptionItemMeta[] = [
  {
    id: "env_secrets",
    labelKey: "approval.highRiskEnvSecretsLabel",
    scopeKey: "approval.highRiskEnvSecretsScope",
    riskKey: "approval.highRiskEnvSecretsRisk",
  },
  {
    id: "system_credentials",
    labelKey: "approval.highRiskSystemCredentialsLabel",
    scopeKey: "approval.highRiskSystemCredentialsScope",
    riskKey: "approval.highRiskSystemCredentialsRisk",
  },
  {
    id: "credential_egress",
    labelKey: "approval.highRiskCredentialEgressLabel",
    scopeKey: "approval.highRiskCredentialEgressScope",
    riskKey: "approval.highRiskCredentialEgressRisk",
  },
  {
    id: "publish_deploy",
    labelKey: "approval.highRiskPublishDeployLabel",
    scopeKey: "approval.highRiskPublishDeployScope",
    riskKey: "approval.highRiskPublishDeployRisk",
  },
  {
    id: "git_force_push",
    labelKey: "approval.highRiskGitForcePushLabel",
    scopeKey: "approval.highRiskGitForcePushScope",
    riskKey: "approval.highRiskGitForcePushRisk",
  },
  {
    id: "privilege_system",
    labelKey: "approval.highRiskPrivilegeSystemLabel",
    scopeKey: "approval.highRiskPrivilegeSystemScope",
    riskKey: "approval.highRiskPrivilegeSystemRisk",
  },
  {
    id: "process_control",
    labelKey: "approval.highRiskProcessControlLabel",
    scopeKey: "approval.highRiskProcessControlScope",
    riskKey: "approval.highRiskProcessControlRisk",
  },
  {
    id: "destructive_delete",
    labelKey: "approval.highRiskDestructiveDeleteLabel",
    scopeKey: "approval.highRiskDestructiveDeleteScope",
    riskKey: "approval.highRiskDestructiveDeleteRisk",
  },
  {
    id: "dynamic_exec",
    labelKey: "approval.highRiskDynamicExecLabel",
    scopeKey: "approval.highRiskDynamicExecScope",
    riskKey: "approval.highRiskDynamicExecRisk",
  },
];

function modeLabel(mode: ApprovalMode): string {
  switch (mode) {
    case "auto":
      return t("approval.modeAutoLabel");
    case "trusted":
      return t("approval.modeTrustedLabel");
    case "manual":
      return t("approval.modeManualLabel");
    case "unattended":
      return t("approval.modeUnattendedLabel");
    default:
      return t("approval.modeSmartLabel");
  }
}

export function HighRiskExemptionsSection(props: {
  onFeedback?: (ok: boolean, text: string) => void;
}) {
  const [busyID, setBusyID] = createSignal<string | null>(null);

  const configured = createMemo(() => configuredHighRiskExemptions(approvalPolicy()));
  const active = createMemo(() => activeHighRiskExemptions(approvalPolicy()));
  const configuredSet = createMemo(() => new Set<HighRiskExemption>(configured()));
  const currentMode = (): ApprovalMode => approvalPolicy().mode || "auto";
  const isModeInactive = () =>
    configured().length > 0 && currentMode() !== "auto" && currentMode() !== "trusted";
  const bashOverrideRule = () => {
    const bash = approvalPolicy().bash;
    return bash === "ask" || bash === "smart" ? bash : "";
  };
  const isBashOverridden = () =>
    !isModeInactive() && configured().length > 0 && Boolean(bashOverrideRule());

  const handleToggle = async (item: HighRiskExemptionItemMeta, next: boolean) => {
    if (busyID()) return;
    if (next) {
      const ok = await confirmAction(
        t("approval.highRiskExemptionConfirm", {
          label: t(item.labelKey),
          scope: t(item.scopeKey),
          risk: t(item.riskKey),
        }),
        { danger: true }
      );
      if (!ok) return;
    }
    setBusyID(item.id);
    try {
      await toggleHighRiskExemption(item.id, next);
      props.onFeedback?.(true, t("models.policyUpdated"));
    } catch (err) {
      props.onFeedback?.(false, errorMessageOf(err, t("models.policyUpdateFailed")));
    } finally {
      setBusyID(null);
    }
  };

  const handleClearAll = async () => {
    if (busyID()) return;
    setBusyID("all");
    try {
      await clearHighRiskExemptions();
      props.onFeedback?.(true, t("models.policyUpdated"));
    } catch (err) {
      props.onFeedback?.(false, errorMessageOf(err, t("models.policyUpdateFailed")));
    } finally {
      setBusyID(null);
    }
  };

  return (
    <SettingGroup
      title={t("approval.highRiskExemptionsTitle")}
      tip={t("approval.highRiskExemptionsDesc")}
      action={
        <div class="flex items-center gap-2">
          <Show when={active().length > 0}>
            <span class="inline-flex items-center gap-1 rounded-md border border-[var(--danger-border)] bg-[var(--danger-surface)] px-2 py-0.5 text-[11px] font-medium text-[var(--danger-text)]">
              <ShieldOff size={11} />
              {t("approval.highRiskExemptionsActiveBadge", { count: active().length })}
            </span>
          </Show>
          <Show when={configured().length > 0}>
            <button
              type="button"
              disabled={busyID() !== null}
              onClick={() => void handleClearAll()}
              class="inline-flex items-center gap-1 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] hover:bg-[var(--bg-hover)] px-2.5 py-1 text-[11.5px] font-medium text-[var(--text-secondary)] transition-colors cursor-pointer disabled:opacity-50"
            >
              <RotateCcw size={11.5} />
              {t("approval.highRiskExemptionsClearAll", { count: configured().length })}
            </button>
          </Show>
        </div>
      }
    >
      <Show when={isModeInactive()}>
        <div class="flex items-start gap-2.5 bg-[var(--warn-surface)]/70 px-4 py-3 text-[12px] leading-relaxed text-[var(--warn-text)]">
          <AlertTriangle size={14} class="mt-0.5 shrink-0" />
          <span>{t("approval.highRiskExemptionsModeInactive", { mode: modeLabel(currentMode()) })}</span>
        </div>
      </Show>
      <Show when={isBashOverridden()}>
        <div class="flex items-start gap-2.5 bg-[var(--warn-surface)]/70 px-4 py-3 text-[12px] leading-relaxed text-[var(--warn-text)]">
          <AlertTriangle size={14} class="mt-0.5 shrink-0" />
          <span>
            {t("approval.highRiskExemptionsBashOverridden", {
              rule:
                bashOverrideRule() === "smart"
                  ? t("approval.shellAllowSafeOnly")
                  : t("models.ask"),
            })}
          </span>
        </div>
      </Show>

      <For each={EXEMPTION_ITEMS}>
        {(item) => {
          const isEnabled = () => configuredSet().has(item.id);
          return (
            <div
              class={`flex items-start justify-between gap-4 px-5 py-3.5 transition-colors ${
                isEnabled() ? "bg-[var(--danger-surface)]/35" : ""
              }`}
            >
              <div class="min-w-0 flex-1 space-y-1">
                <div class="flex items-center gap-2">
                  <span class="text-[13.5px] font-medium text-[var(--text-primary)]">
                    {t(item.labelKey)}
                  </span>
                  <Show when={isEnabled()}>
                    <span class="inline-flex items-center gap-1 rounded border border-[var(--danger-border)] bg-[var(--danger-surface)] px-1.5 py-0.5 text-[10.5px] font-medium text-[var(--danger-text)]">
                      <ShieldOff size={10} />
                      {t("models.autoAllow")}
                    </span>
                  </Show>
                </div>
                <p class="text-[11.5px] leading-snug text-[var(--text-secondary)]">
                  <span class="font-medium text-[var(--text-muted)]">
                    {t("approval.highRiskExemptionScopePrefix")}
                  </span>
                  <span class="font-mono text-[11px]">{t(item.scopeKey)}</span>
                </p>
                <p class="text-[11.5px] leading-snug text-[var(--text-muted)]">
                  <span class="font-medium text-[var(--warn-text)]">
                    {t("approval.highRiskExemptionRiskPrefix")}
                  </span>
                  <span>{t(item.riskKey)}</span>
                </p>
              </div>
              <div class="pt-0.5 shrink-0">
                <ToggleSwitch
                  checked={isEnabled()}
                  disabled={busyID() !== null}
                  onChange={(next) => void handleToggle(item, next)}
                />
              </div>
            </div>
          );
        }}
      </For>

      <div class="flex items-start gap-2.5 bg-[var(--bg-inset)]/60 px-5 py-3 text-[11.5px] leading-relaxed text-[var(--text-muted)]">
        <ShieldAlert size={14} class="mt-0.5 shrink-0 text-[var(--text-secondary)]" />
        <span>{t("approval.highRiskExemptionsFloorNotice")}</span>
      </div>
    </SettingGroup>
  );
}
