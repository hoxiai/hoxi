// web/src/components/settings/GlobalPermissionRulesSection.tsx
import { createMemo, createSignal, For, Show } from "solid-js";
import { X } from "lucide-solid";
import { t } from "../../i18n";
import { errorMessageOf, updateGlobalPermissions, workspace } from "../../store/workspace";
import {
  extractGlobalPermissionRules,
  type PersistedGlobalPermissionRule,
} from "../approval/approval-helpers";
import { SettingGroup } from "./setting-controls";

export function GlobalPermissionRulesSection(props: {
  onFeedback?: (ok: boolean, text: string) => void;
}) {
  const [busyKey, setBusyKey] = createSignal<string | null>(null);
  const rules = createMemo(() =>
    extractGlobalPermissionRules(workspace.globalConfig?.permission)
  );

  const onRemove = async (rule: PersistedGlobalPermissionRule) => {
    const key = `${rule.tool}\x00${rule.pattern}`;
    if (busyKey()) return;
    setBusyKey(key);
    try {
      await updateGlobalPermissions({ [rule.tool]: { [rule.pattern]: null } });
      props.onFeedback?.(true, t("models.policyUpdated"));
    } catch (err) {
      props.onFeedback?.(false, errorMessageOf(err, t("models.policyUpdateFailed")));
    } finally {
      setBusyKey(null);
    }
  };

  return (
    <Show when={rules().length > 0}>
      <SettingGroup
        title={t("approval.globalRulesTitle")}
        tip={t("approval.globalRulesDesc")}
      >
        <div class="divide-y divide-[var(--border-subtle)] max-h-[240px] overflow-y-auto">
          <For each={rules()}>
            {(rule) => {
              const key = `${rule.tool}\x00${rule.pattern}`;
              return (
                <div class="flex items-center justify-between gap-3 px-4 py-2.5 text-[12px]">
                  <div class="flex items-center gap-2 min-w-0 flex-1">
                    <span class="shrink-0 rounded bg-[var(--bg-inset)] px-1.5 py-0.5 font-mono text-[10.5px] text-[var(--text-secondary)]">
                      {rule.tool}
                    </span>
                    <span
                      class={`shrink-0 rounded border px-1.5 py-0.5 text-[10.5px] font-medium ${
                        rule.decision === "deny"
                          ? "border-[var(--danger-border)] bg-[var(--danger-surface)] text-[var(--danger-text)]"
                          : "border-[var(--ok-border)] bg-[var(--ok-surface)] text-[var(--ok-text)]"
                      }`}
                    >
                      {rule.decision === "deny"
                        ? t("approval.globalRuleDeny")
                        : t("approval.globalRuleAllow")}
                    </span>
                    <code
                      class="truncate font-mono text-[11.5px] text-[var(--text-primary)]"
                      title={rule.pattern}
                    >
                      {rule.pattern}
                    </code>
                  </div>
                  <button
                    type="button"
                    disabled={busyKey() !== null}
                    onClick={() => void onRemove(rule)}
                    class="shrink-0 inline-flex items-center gap-1 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] hover:bg-[var(--danger-surface)] hover:text-[var(--danger-text)] hover:border-[var(--danger-border)] px-2.5 py-1 text-[11.5px] font-medium text-[var(--text-secondary)] transition-colors cursor-pointer disabled:opacity-50"
                  >
                    <X size={12} />
                    {t("approval.globalRuleRemove")}
                  </button>
                </div>
              );
            }}
          </For>
        </div>
      </SettingGroup>
    </Show>
  );
}
