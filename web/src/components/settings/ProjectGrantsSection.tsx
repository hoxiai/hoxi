import { createSignal, For, onMount, Show } from "solid-js";
import { RefreshCw } from "lucide-solid";
import { t } from "../../i18n";
import {
  approvalPolicy, approvalReasonLabel, loadProjectGrants, projectGrants,
  projectGrantsFailed, revokeProjectGrant,
} from "../../store/workspace";
import { SettingGroup } from "./setting-controls";

export function ProjectGrantsSection() {
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal(false);
  const active = () => ["auto", "trusted"].includes(approvalPolicy().mode) &&
    (!approvalPolicy().bash || approvalPolicy().bash === "allow");

  async function refresh(removeID?: string) {
    if (busy()) return;
    setBusy(true);
    setError(false);
    try {
      if (removeID) await revokeProjectGrant(removeID);
      else await loadProjectGrants();
    } catch {
      setError(true);
    } finally {
      setBusy(false);
    }
  }
  onMount(() => void refresh());

  return (
    <SettingGroup title={t("approval.developmentTitle")} action={
      <button type="button" aria-label={t("approval.auditRefresh")} disabled={busy()} onClick={() => void refresh()}
        class="rounded-lg p-1.5 text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] cursor-pointer">
        <RefreshCw size={14} class={busy() ? "animate-spin" : ""} />
      </button>
    }>
      <div class="space-y-1.5 px-4 py-3 text-xs text-[var(--text-secondary)]">
        <p>{t("approval.developmentHint")}</p>
        <Show when={!active()}><p class="text-[var(--warn-text)]">{t("approval.developmentInactive")}</p></Show>
        <Show when={error() || projectGrantsFailed()}>
          <p role="alert" class="text-[var(--danger-text)]">{t(error() ? "approval.grantRevokeFailed" : "approval.grantLoadFailed")}</p>
        </Show>
        <Show when={!busy() && !projectGrantsFailed() && !projectGrants().length}>
          <p class="text-[var(--text-muted)]">{t("approval.developmentEmpty")}</p>
        </Show>
      </div>
      <div class="max-h-64 overflow-y-auto divide-y divide-[var(--border-subtle)]">
        <For each={projectGrants()}>{(grant) => (
          <div class="flex items-center gap-3 px-4 py-3 text-xs">
            <div class="min-w-0 flex-1 break-all space-y-1">
              <span class="text-[var(--text-secondary)]">{approvalReasonLabel(grant.kind)} · {grant.directory}</span>
              <code class="block text-[var(--text-primary)]">{grant.executable} · {grant.action}</code>
            </div>
            <button type="button" disabled={busy()} onClick={() => void refresh(grant.id)}
              class="rounded-lg border border-[var(--border-subtle)] px-2 py-1 text-[var(--text-secondary)] hover:text-[var(--danger-text)] disabled:opacity-50 cursor-pointer">
              {t("approval.revokeGrant")}
            </button>
          </div>
        )}</For>
      </div>
    </SettingGroup>
  );
}
