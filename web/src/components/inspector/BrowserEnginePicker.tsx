import { For, onMount, Show } from "solid-js";
import { ExternalLink, RefreshCw } from "lucide-solid";
import { t } from "../../i18n";
import {
  browserEngineBusy, browserEngineError, browserEngineInfo, browserEngineLabel,
  browserEngines, openExternalURL, updateBrowserEngine,
} from "../../store/workspace";

export default function BrowserEnginePicker(props: { recovery?: boolean }) {
  onMount(() => void updateBrowserEngine());
  const selected = () => browserEngineInfo()?.engine || "auto";
  const effective = () => browserEngineInfo()?.effective || undefined;
  const missing = () => browserEngineInfo()?.effective === "";
  const link = "inline-flex items-center gap-1 text-[var(--accent-text)] hover:underline cursor-pointer disabled:opacity-50";
  return <div class="min-w-0 flex flex-col gap-1.5 text-xs" classList={{ "my-1 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] p-2.5": props.recovery }}>
    <Show when={missing() || props.recovery}>
      <p role="status" class="text-[var(--text-secondary)]">{t(effective() ? "inspector.browser.engineRetryTask"
        : selected() === "auto" ? "inspector.browser.engineMissing" : "inspector.browser.engineReconfirm")}</p>
    </Show>
    <div class="flex flex-wrap items-center gap-2">
      <select aria-label={t("inspector.browser.engineLabel")} disabled={browserEngineBusy()}
        class="min-w-0 max-w-full cursor-pointer rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-3 py-1.5 text-[13px] font-medium text-[var(--text-primary)]"
        value={selected()} onChange={e => {
          const engine = browserEngines.find(v => v === e.currentTarget.value);
          e.currentTarget.value = selected();
          if (engine) void updateBrowserEngine(engine);
        }}>
        <For each={browserEngines}>{engine => <option value={engine} disabled={engine !== "auto" && engine !== "custom" && !browserEngineInfo()?.detected?.includes(engine)}>
          {browserEngineLabel(engine)}
        </option>}</For>
      </select>
      <button type="button" class={link} disabled={browserEngineBusy()} onClick={() => void updateBrowserEngine()}>
        <RefreshCw size={12} classList={{ "animate-spin": browserEngineBusy() }} />{t("inspector.browser.engineRetry")}
      </button>
    </div>
    <Show when={effective()}>{engine => <span class="text-[var(--text-muted)]">{t("inspector.browser.engineDetected", { name: browserEngineLabel(engine()) })}</span>}</Show>
    <Show when={missing() || selected() === "custom" || (props.recovery && !effective())}>
      <div class="flex flex-wrap gap-x-3 gap-y-1">
        <button type="button" disabled={browserEngineBusy()} class={link} onClick={() => void updateBrowserEngine("custom")}>{t("inspector.browser.enginePick")}</button>
        <Show when={!effective()}>
          <button type="button" class={link} onClick={() => openExternalURL("https://www.google.com/chrome/")}>{t("inspector.browser.engineInstall")}<ExternalLink size={12} /></button>
          <button type="button" class={link} title={t("inspector.browser.portableHint")} onClick={() => openExternalURL("https://googlechromelabs.github.io/chrome-for-testing/#stable")}>{t("inspector.browser.enginePortable")}<ExternalLink size={12} /></button>
        </Show>
      </div>
    </Show>
    <Show when={browserEngineError()}><p role="alert" class="text-[var(--danger-text)]">{browserEngineError()}</p></Show>
  </div>;
}
