import { createMemo, createSignal, For, onCleanup, onMount, Show } from "solid-js";
import { t } from "../../i18n";
import {
  CLI_BACKUP_COUNT, LOCAL_CLI_RUNTIME_PROVIDERS, cliBackupCandidates, cliBackupRule,
  fetchAgyChannel, sharesCLIChannel, updateCLIBackupRule, workspace, type AgyChannelStatus,
} from "../../store/workspace";
import { SettingGroup, SettingRow, ToggleSwitch } from "./setting-controls";

const selectClass = "max-w-[60%] truncate rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2 py-1.5 text-xs text-[var(--text-primary)]";
const actionClass = "text-xs text-[var(--accent-primary)] hover:underline disabled:opacity-50 cursor-pointer";

export function CliRecoverySection() {
  const [source, setSource] = createSignal("antigravity");
  const [channel, setChannel] = createSignal<AgyChannelStatus>();
  const [pending, setPending] = createSignal(false);
  const [failed, setFailed] = createSignal(false);
  const [saveError, setSaveError] = createSignal(false);
  const rule = createMemo(() => cliBackupRule(source()));
  const keys = createMemo(() => cliBackupCandidates(source()).map((m) => `${m.providerID}/${m.modelID}`));
  const hasTarget = () => rule().targets.some((key) => keys().includes(key));
  const name = (id: string) => workspace.providers.find((p) => p.id === id)?.name || id;
  const save = (enabled: boolean, targets: string[]) => setSaveError(!updateCLIBackupRule(source(), { enabled, targets }));
  let disposed = false;
  const load = async (change?: { strictProxy: boolean } | { reset: true }) => {
    if (pending()) return;
    setPending(true);
    try {
      const status = await fetchAgyChannel(change);
      if (disposed) return;
      setChannel(status);
      setFailed(false);
    } catch {
      if (!disposed) setFailed(true);
    } finally {
      if (!disposed) setPending(false);
    }
  };
  onMount(() => void load());
  onCleanup(() => { disposed = true; });
  const statusText = () => {
    const st = channel();
    if (failed()) return t("settings.cliChannelFailed");
    if (!st) return t("common.loading");
    if (st.probing) return t("settings.cliProbing");
    if (!st.cooldownUntil) return t("settings.cliNotPaused");
    if (st.cooldownUntil <= Date.now()) return t("settings.cliProbeReady");
    return t("settings.cliPausedUntil", { time: new Date(st.cooldownUntil).toLocaleTimeString() });
  };

  return (
    <SettingGroup title={t("settings.cliRecovery")}>
      <SettingRow label={t("settings.agyStrict")} tip={t("settings.agyStrictHint")}>
        <ToggleSwitch checked={Boolean(channel()?.strictProxy)} disabled={!channel() || pending() || failed()}
          onChange={(strictProxy) => void load({ strictProxy })} />
      </SettingRow>
      <div class="flex flex-wrap items-center justify-between gap-2 px-5 py-3 text-xs text-[var(--text-secondary)]">
        <span role="status">{statusText()}</span>
        <div class="flex gap-3">
          <button type="button" class={actionClass} disabled={pending()} onClick={() => void load()}>{t("settings.appGrantRefresh")}</button>
          <Show when={channel()?.cooldownUntil}>
            <button type="button" class={actionClass} disabled={pending()} onClick={() => void load({ reset: true })}>{t("settings.cliResetPause")}</button>
          </Show>
        </div>
      </div>
      <SettingRow label={t("settings.cliSource")}>
        <select class={selectClass} aria-label={t("settings.cliSource")} value={source()} onChange={(e) => setSource(e.currentTarget.value)}>
          <For each={[...LOCAL_CLI_RUNTIME_PROVIDERS]}>{(id) => <option value={id}>{name(id)}</option>}</For>
        </select>
      </SettingRow>
      <For each={Array.from({ length: CLI_BACKUP_COUNT }, (_, i) => i)}>{(index) => {
        const value = () => rule().targets[index] || "";
        const label = () => t("settings.cliBackupSlot", { n: index + 1 });
        return (
          <SettingRow label={label()}>
            <select class={selectClass} aria-label={label()} value={value()} onChange={(e) => {
              const next = [...rule().targets];
              next[index] = e.currentTarget.value;
              save(false, next);
            }}>
              <option value="">{t("settings.cliNoBackup")}</option>
              <Show when={value() && !keys().includes(value())}>
                <option value={value()} selected disabled>{t("settings.cliBackupUnavailable", { model: value() })}</option>
              </Show>
              <For each={keys()}>{(key) => (
                <option value={key} selected={value() === key} disabled={rule().targets.some((other, i) =>
                  i !== index && !!other && sharesCLIChannel(other.split("/")[0], key.split("/")[0]))}>{key}</option>
              )}</For>
            </select>
          </SettingRow>
        );
      }}</For>
      <div class="space-y-2 px-5 py-4">
        <div class="flex items-center justify-between gap-4 text-sm font-medium text-[var(--text-primary)]">
          <span>{t("settings.cliAuto", { cli: name(source()) })}</span>
          <ToggleSwitch checked={rule().enabled} disabled={!rule().enabled && !hasTarget()} onChange={(enabled) => save(enabled, rule().targets)} />
        </div>
        <p class="text-xs leading-5 text-[var(--text-muted)]">{t("settings.cliConsent")}</p>
        <Show when={saveError()}><p role="alert" class="text-xs text-[var(--danger-text)]">{t("settings.cliSaveError")}</p></Show>
      </div>
    </SettingGroup>
  );
}
