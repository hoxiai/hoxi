// web/src/components/settings/SettingsSystemRuntimeTab.tsx
import { createSignal, For, onMount, Show } from "solid-js";
import { Activity, ArrowUpCircle, CheckCircle2, ChevronRight, Copy, Download, ExternalLink, KeyRound, RefreshCw, RotateCcw, ShieldCheck } from "lucide-solid";
import type { SystemRuntimeInfo, UpdateDownloadSource } from "../../services/api";
import {
  appSettings,
  BROWSER_IDLE_MINUTE_PRESETS,
  checkDesktopUpdate,
  desktopUpdateActiveSourceLabel,
  desktopUpdateButtonLabel,
  desktopUpdateDetailLabel,
  desktopUpdateProgressPercent,
  desktopUpdateSpeedEtaLabel,
  desktopUpdateStatusLabel,
  desktopUpdater,
  errorMessageOf,
  fetchSystemRuntimeInfo,
  formatDesktopReleaseNotes,
  getAcceleratedUpdateMirrorUrl,
  getGitHubUpdateMirrorUrl,
  isDesktopUpdateInstalling,
  openExternalURL,
  openProviderModal,
  refreshDesktopUpdateStatus,
  reloadRuntimeCatalogs,
  resetAllAppSettings,
  resetProviderTelemetry,
  setDesktopUpdateSource,
  startDesktopUpdate,
  updateAppSetting,
  workspace,
} from "../../store/workspace";
import { Spinner } from "../icons";
import UpdateProgressBar from "../layout/UpdateProgressBar";
import { t } from "../../i18n";
import { SettingGroup, SettingRow, ToggleSwitch } from "./setting-controls";
import { confirmAction } from "./confirm-dialog";
import { CliCommandSection } from "./CliCommandSection";
import { CliRecoverySection } from "./CliRecoverySection";
import { StorageCleanupSection } from "./StorageCleanupSection";
import BrowserEnginePicker from "../inspector/BrowserEnginePicker";

export function SystemRuntimeSettingsTab() {
  const [sysInfo, setSysInfo] = createSignal<SystemRuntimeInfo | null>(null);
  const [reloadingRuntime, setReloadingRuntime] = createSignal(false);
  const [actionToast, setActionToast] = createSignal<string | null>(null);

  const fetchInfo = async () => {
    try {
      setSysInfo(await fetchSystemRuntimeInfo());
    } catch {
      /* ignore */
    }
  };

  onMount(() => {
    void fetchInfo();
    void refreshDesktopUpdateStatus();
    if (!desktopUpdater.hasChecked) {
      void checkDesktopUpdate(false);
    }
  });

  const showToast = (msg: string) => {
    setActionToast(msg);
    setTimeout(() => setActionToast(null), 3000);
  };

  const onReloadRuntime = async () => {
    if (reloadingRuntime()) return;
    setReloadingRuntime(true);
    try {
      await Promise.all([reloadRuntimeCatalogs(), fetchInfo()]);
      showToast(t("settings.runtimeReloadSuccess"));
    } catch (err) {
      showToast(
        t("settings.runtimeReloadFailed", {
          error: errorMessageOf(err, t("common.error")),
        })
      );
    } finally {
      setReloadingRuntime(false);
    }
  };

  const nativeEngineReady = () =>
    sysInfo() ? sysInfo()!.nativeEngineReady !== false : workspace.connected;

  const localGatewayEndpoint = () => {
    const raw = (sysInfo()?.wsBaseURL || "").trim();
    if (!raw) return "—";
    return raw.replace(/^ws(s?):\/\//i, "http$1://");
  };

  const onClearTelemetry = async () => {
    await resetProviderTelemetry();
    showToast(t("settings.resetTelemetrySuccess"));
  };

  const onResetSettings = async () => {
    if (!(await confirmAction(t("settings.resetSettingsConfirm")))) return;
    resetAllAppSettings();
    showToast(t("settings.resetSettingsSuccess"));
  };

  const currentVer = () => workspace.appVersion || sysInfo()?.appVersion || "";
  const hasNewVersion = () => Boolean(desktopUpdater.result?.needUpdate);

  return (
    <div class="space-y-6">
      {/* 1. Desktop Version & Online Updates (Hero Card) */}
      <SettingGroup
        title={t("settings.sectionUpdaterTitle")}
        tip={t("settings.sectionUpdaterDesc")}
      >
        {/* Hero Header Row */}
        <div class="flex flex-wrap items-center justify-between gap-4 px-5 py-4">
          <div class="flex items-center gap-3.5 min-w-0">
            <div
              class={`flex h-11 w-11 shrink-0 items-center justify-center rounded-2xl border transition-colors ${
                hasNewVersion()
                  ? "border-[var(--accent-border)] bg-[var(--accent-surface)] text-[var(--accent-primary)] shadow-2xs"
                  : desktopUpdater.result && !desktopUpdater.result.needUpdate
                    ? "border-emerald-500/25 bg-emerald-500/10 text-emerald-500"
                    : "border-[var(--border-subtle)] bg-[var(--bg-panel)] text-[var(--text-secondary)]"
              }`}
            >
              <Show
                when={!desktopUpdater.result || desktopUpdater.result.needUpdate}
                fallback={<CheckCircle2 size={20} />}
              >
                <ArrowUpCircle size={20} />
              </Show>
            </div>

            <div class="min-w-0 space-y-1">
              <div class="flex flex-wrap items-center gap-2">
                <span class="text-[15px] font-semibold text-[var(--text-primary)]">
                  Hoxi Desktop
                </span>
                <span class="rounded-md border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2 py-0.5 font-mono text-[12px] font-medium text-[var(--text-secondary)]">
                  {currentVer() ? `v${currentVer()}` : t("common.loading")}
                </span>
                <Show when={hasNewVersion()}>
                  <span class="text-[12px] text-[var(--text-faint)]">→</span>
                  <span class="inline-flex items-center gap-1 rounded-full border border-[var(--accent-border)] bg-[var(--accent-surface)] px-2.5 py-0.5 font-mono text-[11px] font-semibold text-[var(--accent-primary)]">
                    v{desktopUpdater.result?.latestVersion}
                  </span>
                </Show>
              </div>

              <Show when={desktopUpdater.error || desktopUpdater.result}>
                <div class="text-[12px] text-[var(--text-muted)] truncate">
                  <Show
                    when={!desktopUpdater.error}
                    fallback={
                      <span class="text-rose-500">
                        {hasNewVersion()
                          ? t("header.updateError", { error: desktopUpdater.error || "" })
                          : `${t("settings.updaterCheckFailed")} (${desktopUpdater.error})`}
                      </span>
                    }
                  >
                    <Show when={desktopUpdater.result}>
                      {(res) => (
                        <Show
                          when={res().needUpdate}
                          fallback={
                            <span class="inline-flex items-center gap-1.5 text-emerald-500 font-medium">
                              <span class="h-1.5 w-1.5 rounded-full bg-emerald-500" />
                              {t("settings.updaterAlreadyLatest")}
                            </span>
                          }
                        >
                          <span class="text-[var(--text-secondary)]">
                            {desktopUpdater.nativeAvailable
                              ? t("header.updateNativeExplanation")
                              : t("settings.updaterNewVersionFound", {
                                  version: `v${res().latestVersion}`,
                                })}
                          </span>
                        </Show>
                      )}
                    </Show>
                  </Show>
                </div>
              </Show>
            </div>
          </div>

          {/* Right Action Cluster */}
          <div class="flex items-center gap-2 shrink-0">
            <Show when={hasNewVersion() && desktopUpdater.nativeAvailable}>
              <button
                type="button"
                disabled={isDesktopUpdateInstalling()}
                onClick={() => void startDesktopUpdate()}
                class="hoxi-press inline-flex items-center gap-1.5 rounded-xl bg-[var(--accent-primary)] hover:opacity-90 px-4 py-2 text-[13px] font-semibold text-[var(--accent-foreground)] shadow-xs transition-opacity cursor-pointer disabled:opacity-50 disabled:cursor-wait"
              >
                <Show when={isDesktopUpdateInstalling()} fallback={<ArrowUpCircle size={14} />}>
                  <Spinner class="h-3.5 w-3.5" />
                </Show>
                <span>
                  {isDesktopUpdateInstalling()
                    ? desktopUpdateButtonLabel()
                    : t("header.updateInApp")}
                </span>
              </button>
            </Show>

            <button
              type="button"
              disabled={desktopUpdater.isChecking}
              onClick={() => void checkDesktopUpdate(true)}
              title={t("settings.updaterCheckNowBtn")}
              class={
                hasNewVersion() && desktopUpdater.nativeAvailable
                  ? "hoxi-press inline-flex items-center justify-center rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] hover:bg-[var(--bg-hover)] p-2 text-[var(--text-secondary)] hover:text-[var(--text-primary)] transition-colors cursor-pointer disabled:opacity-50"
                  : "hoxi-press inline-flex items-center gap-1.5 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] hover:bg-[var(--bg-hover)] hover:border-[var(--border-strong)] px-3.5 py-2 text-[13px] font-medium text-[var(--text-primary)] shadow-2xs transition-colors cursor-pointer disabled:opacity-50"
              }
            >
              <Show when={desktopUpdater.isChecking} fallback={<RefreshCw size={13} />}>
                <Spinner class="h-3.5 w-3.5" />
              </Show>
              <Show when={!(hasNewVersion() && desktopUpdater.nativeAvailable)}>
                <span>
                  {desktopUpdater.isChecking
                    ? t("settings.updaterCheckingBtn")
                    : t("settings.updaterCheckNowBtn")}
                </span>
              </Show>
            </button>
          </div>
        </div>

        {/* Active Self-Update Progress */}
        <Show when={isDesktopUpdateInstalling()}>
          <div
            role="status"
            class="px-5 py-3.5 bg-[var(--bg-inset)]/55 space-y-2 text-[12px] text-[var(--text-secondary)]"
          >
            <div class="flex items-center justify-between gap-2">
              <span class="inline-flex items-center gap-2 font-medium text-[var(--text-primary)]">
                <Spinner class="h-3.5 w-3.5 text-[var(--accent-primary)] shrink-0" />
                <span>{desktopUpdateStatusLabel()}</span>
                <Show when={desktopUpdateActiveSourceLabel()}>
                  <span class="rounded-md border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-1.5 py-0.5 text-[10px] font-medium text-[var(--text-muted)]">
                    {desktopUpdateActiveSourceLabel()}
                  </span>
                </Show>
              </span>
              <Show when={desktopUpdateProgressPercent(desktopUpdater.progress) !== undefined}>
                <span class="font-mono font-semibold text-[var(--accent-primary)]">
                  {desktopUpdateProgressPercent(desktopUpdater.progress)}%
                </span>
              </Show>
            </div>
            <UpdateProgressBar
              percent={desktopUpdateProgressPercent(desktopUpdater.progress)}
              label={desktopUpdateStatusLabel()}
            />
            <div class="flex flex-wrap items-center justify-between gap-2 text-[11px] text-[var(--text-muted)]">
              <span
                class={
                  desktopUpdater.progress?.phase === "downloading" &&
                  (desktopUpdater.progress?.downloadedBytes || 0) > 0
                    ? "font-mono"
                    : ""
                }
              >
                {desktopUpdateDetailLabel()}
              </span>
              <Show when={desktopUpdateSpeedEtaLabel()}>
                <span class="font-mono">{desktopUpdateSpeedEtaLabel()}</span>
              </Show>
            </div>
            <Show when={desktopUpdater.downloadSlow}>
              <div class="rounded-xl border border-amber-500/30 bg-amber-500/10 p-2.5 text-[11px] leading-relaxed text-amber-600 dark:text-amber-400">
                {t("header.updateSlowHint")}
              </div>
            </Show>
          </div>
        </Show>

        {/* Package-Manager Managed Install Notice */}
        <Show when={desktopUpdater.managedBy}>
          <div class="px-5 py-3 bg-[var(--bg-inset)]/55 flex flex-wrap items-center justify-between gap-2 text-[12px] text-[var(--text-secondary)]">
            <span>
              {t("header.updateManagedByNotice", { manager: desktopUpdater.managedBy || "" })}
            </span>
            <Show when={desktopUpdater.upgradeCommand}>
              <button
                type="button"
                onClick={() => {
                  const cmd = desktopUpdater.upgradeCommand;
                  if (cmd && navigator.clipboard) {
                    void navigator.clipboard.writeText(cmd);
                    showToast(t("header.updateCommandCopied"));
                  }
                }}
                title={t("header.updateCopyCommand")}
                class="inline-flex items-center gap-1.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] hover:bg-[var(--bg-hover)] px-2.5 py-1 font-mono text-[11.5px] text-[var(--text-primary)] transition-colors cursor-pointer"
              >
                <code>{desktopUpdater.upgradeCommand}</code>
                <Copy size={12} class="text-[var(--text-muted)]" />
              </button>
            </Show>
          </div>
        </Show>

        {/* Draining Notice */}
        <Show when={desktopUpdater.draining}>
          <div class="px-5 py-3 bg-amber-500/8 text-[12px] text-amber-600 dark:text-amber-400 flex items-center gap-2">
            <span class="h-2 w-2 rounded-full bg-amber-500 animate-pulse shrink-0" />
            <span>{t("header.updateDrainingNotice")}</span>
          </div>
        </Show>

        {/* Expandable Release Notes & Manual Installer Links when Update Available */}
        <Show when={desktopUpdater.result?.needUpdate && desktopUpdater.result}>
          {(res) => (
            <div class="px-5 py-4 bg-[var(--bg-panel)]/45 space-y-3">
              <Show when={formatDesktopReleaseNotes(res())}>
                {(notes) => (
                  <div class="rounded-xl border border-[var(--border-subtle)]/80 bg-[var(--bg-inset)]/55 px-4 py-3 space-y-1.5">
                    <div class="flex items-center justify-between gap-2">
                      <span class="text-[12px] font-semibold text-[var(--text-primary)]">
                        {res().title || t("settings.updaterReleaseNotesTitle")}
                      </span>
                      <Show when={res().checkedAt}>
                        <span class="font-mono text-[11px] text-[var(--text-faint)]">
                          {new Date(res().checkedAt).toLocaleDateString()}
                        </span>
                      </Show>
                    </div>
                    <div class="text-[12px] leading-relaxed text-[var(--text-secondary)] max-h-[160px] overflow-y-auto whitespace-pre-wrap font-sans">
                      {notes()}
                    </div>
                  </div>
                )}
              </Show>

              {/* Footer: SHA-256 verification badge + subtle manual download pills */}
              <div class="flex flex-wrap items-center justify-between gap-2 pt-0.5">
                <div class="flex items-center gap-1.5 text-[11px] font-mono text-[var(--text-faint)]">
                  <Show when={res().sha256}>
                    <ShieldCheck size={13} class="text-emerald-500 shrink-0" />
                    <span class=" selectable-text" title={res().sha256}>
                      SHA-256: {res().sha256?.slice(0, 12)}…
                    </span>
                  </Show>
                </div>

                <div class="flex flex-wrap items-center gap-2">
                  <Show when={getAcceleratedUpdateMirrorUrl(res())}>
                    {(cdnUrl) => (
                      <a
                        href={cdnUrl()}
                        target="_blank"
                        rel="noreferrer"
                        onClick={(e) => {
                          e.preventDefault();
                          openExternalURL(cdnUrl());
                        }}
                        class={
                          desktopUpdater.nativeAvailable
                            ? "inline-flex items-center gap-1.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] hover:bg-[var(--bg-hover)] px-2.5 py-1 text-[11.5px] font-medium text-[var(--text-secondary)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
                            : "inline-flex items-center gap-1.5 rounded-xl bg-[var(--accent-primary)] hover:opacity-90 px-3.5 py-1.5 text-[12px] font-medium text-[var(--accent-foreground)] transition-opacity cursor-pointer"
                        }
                      >
                        <Download size={12} />
                        <span>{t("settings.updaterDownloadFromCdnBtn")}</span>
                      </a>
                    )}
                  </Show>
                  <Show when={getGitHubUpdateMirrorUrl(res())}>
                    {(ghUrl) => (
                      <a
                        href={ghUrl()}
                        target="_blank"
                        rel="noreferrer"
                        onClick={(e) => {
                          e.preventDefault();
                          openExternalURL(ghUrl());
                        }}
                        class={
                          desktopUpdater.nativeAvailable || getAcceleratedUpdateMirrorUrl(res())
                            ? "inline-flex items-center gap-1.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] hover:bg-[var(--bg-hover)] px-2.5 py-1 text-[11.5px] font-medium text-[var(--text-secondary)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
                            : "inline-flex items-center gap-1.5 rounded-xl bg-[var(--accent-primary)] hover:opacity-90 px-3.5 py-1.5 text-[12px] font-medium text-[var(--accent-foreground)] transition-opacity cursor-pointer"
                        }
                      >
                        <ExternalLink size={12} />
                        <span>{t("settings.updaterDownloadFromGitHubBtn")}</span>
                      </a>
                    )}
                  </Show>
                  <Show when={!getAcceleratedUpdateMirrorUrl(res()) && !getGitHubUpdateMirrorUrl(res()) && res().downloadUrl}>
                    <a
                      href={res().downloadUrl}
                      target="_blank"
                      rel="noreferrer"
                      onClick={(e) => {
                        e.preventDefault();
                        if (res().downloadUrl) openExternalURL(res().downloadUrl);
                      }}
                      class={
                        desktopUpdater.nativeAvailable
                          ? "inline-flex items-center gap-1.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] hover:bg-[var(--bg-hover)] px-2.5 py-1 text-[11.5px] font-medium text-[var(--text-secondary)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
                          : "inline-flex items-center gap-1.5 rounded-xl bg-[var(--accent-primary)] px-3.5 py-1.5 text-[12px] font-medium text-[var(--accent-foreground)] transition-opacity hover:opacity-90 cursor-pointer"
                      }
                    >
                      <Download size={12} />
                      <span>{t("settings.updaterDownloadNowBtn")}</span>
                    </a>
                  </Show>
                </div>
              </div>
            </div>
          )}
        </Show>

        {/* Update Mirror Source Selector */}
        <SettingRow
          label={t("settings.updaterSourceTitle")}
          tip={t("settings.updaterSourceDesc")}
        >
          <div class="inline-flex items-center rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-inset)] p-0.5 text-[11.5px]">
            <For
              each={
                [
                  { id: "auto", label: () => t("settings.updaterSourceAuto") },
                  { id: "cdn", label: () => t("settings.updaterSourceCdn") },
                  { id: "global", label: () => t("settings.updaterSourceGlobal") },
                ] as const satisfies ReadonlyArray<{ id: UpdateDownloadSource; label: () => string }>
              }
            >
              {(opt) => (
                <button
                  type="button"
                  onClick={() => setDesktopUpdateSource(opt.id)}
                  class={
                    desktopUpdater.downloadSource === opt.id
                      ? "rounded-lg bg-[var(--bg-panel)] px-2.5 py-1 font-semibold text-[var(--text-primary)] shadow-2xs transition-colors cursor-pointer"
                      : "rounded-lg px-2.5 py-1 font-medium text-[var(--text-muted)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
                  }
                >
                  {opt.label()}
                </button>
              )}
            </For>
          </div>
        </SettingRow>
      </SettingGroup>

      {/* 1b. Terminal Command-Line Tool (hoxi) */}
      <CliCommandSection onToast={showToast} />
      <CliRecoverySection />

      {/* 2. Hoxi Native Engine & Gateway Diagnostics */}
      <SettingGroup
        title={t("settings.sectionRuntimeTitle")}
        tip={t("settings.sectionRuntimeDesc")}
        action={
          <button
            type="button"
            onClick={() => void fetchInfo()}
            class="rounded-lg p-1.5 text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
            title={t("common.refresh")}
          >
            <RefreshCw size={14} />
          </button>
        }
      >
        <SettingRow label={t("settings.runtimeStatusLabel")}>
          <span class="inline-flex items-center gap-2 text-[13px] font-medium text-[var(--text-primary)]">
            <span
              class={`h-2.5 w-2.5 rounded-full ${
                nativeEngineReady() ? "bg-[var(--ok)]" : "bg-[var(--warn)] animate-pulse"
              }`}
            />
            {nativeEngineReady()
              ? t("common.ready")
              : sysInfo()
                ? t("settings.engineNotReady")
                : t("common.connecting")}
            <span class="ml-1 rounded-md bg-[var(--bg-panel)] px-2 py-0.5 text-[11.5px] font-medium text-[var(--text-secondary)]">
              {t("settings.engineModeInProcessBadge")}
            </span>
          </span>
        </SettingRow>

        <SettingRow label={t("settings.runtimeGatewayLabel")}>
          <span class="font-mono text-[13px] text-[var(--text-secondary)] selectable-text">
            {localGatewayEndpoint()}
          </span>
        </SettingRow>

        <SettingRow
          label={t("settings.keepAwakeLabel")}
          tip={t("settings.keepAwakeDesc")}
        >
          <Show when={sysInfo()?.status?.keepAwakeActive}>
            <span class="rounded-md bg-emerald-500/15 px-2 py-0.5 text-[11px] font-medium text-emerald-500">
              {t("settings.keepAwakeActiveBadge")}
            </span>
          </Show>
          <ToggleSwitch
            checked={appSettings.keepAwakeWhileRunning}
            onChange={(val) => {
              updateAppSetting("keepAwakeWhileRunning", val);
              setTimeout(() => void fetchInfo(), 150);
            }}
          />
        </SettingRow>

        <SettingRow label={t("inspector.browser.engineLabel")} tip={t("inspector.browser.engineDesc")}>
          <BrowserEnginePicker />
        </SettingRow>

        <SettingRow
          label={t("settings.browserDefaultModeLabel")}
          tip={t("settings.browserDefaultModeDesc")}
        >
          <select
            aria-label={t("settings.browserDefaultModeLabel")}
            value={appSettings.browserDefaultMode}
            onChange={(e) => {
              const next = e.currentTarget.value;
              if (next === "window" || next === "background" || next === "headless") {
                updateAppSetting("browserDefaultMode", next);
              }
            }}
            class="rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-3 py-1.5 text-[13px] font-medium text-[var(--text-primary)] outline-none focus:border-[var(--accent-primary)] cursor-pointer"
          >
            <option value="window">{t("settings.browserDefaultModeWindow")}</option>
            <option value="background">{t("settings.browserDefaultModeBackground")}</option>
            <option value="headless">{t("settings.browserDefaultModeHeadless")}</option>
          </select>
        </SettingRow>

        <SettingRow
          label={t("settings.browserBackgroundScopeLabel")}
          tip={t("settings.browserBackgroundScopeDesc")}
        >
          <select
            aria-label={t("settings.browserBackgroundScopeLabel")}
            value={appSettings.browserBackgroundScope}
            onChange={(e) => {
              const next = e.currentTarget.value;
              if (next === "session" || next === "project") {
                updateAppSetting("browserBackgroundScope", next);
              }
            }}
            class="rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-3 py-1.5 text-[13px] font-medium text-[var(--text-primary)] outline-none focus:border-[var(--accent-primary)] cursor-pointer"
          >
            <option value="session">{t("settings.browserBackgroundScopeSession")}</option>
            <option value="project">{t("settings.browserBackgroundScopeProject")}</option>
          </select>
        </SettingRow>

        <SettingRow
          label={t("settings.browserIdleTimeoutLabel")}
          tip={t("settings.browserIdleTimeoutDesc")}
        >
          <select
            aria-label={t("settings.browserIdleTimeoutLabel")}
            value={String(appSettings.browserIdleMinutes)}
            onChange={(e) => {
              const next = Number(e.currentTarget.value);
              if (Number.isInteger(next) && next >= 0 && next <= 1440) {
                updateAppSetting("browserIdleMinutes", next);
              }
            }}
            class="rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-3 py-1.5 text-[13px] font-medium text-[var(--text-primary)] outline-none focus:border-[var(--accent-primary)] cursor-pointer"
          >
            <Show when={!(BROWSER_IDLE_MINUTE_PRESETS as readonly number[]).includes(appSettings.browserIdleMinutes)}>
              <option value={String(appSettings.browserIdleMinutes)}>
                {t("settings.browserIdleMinutesOption", { minutes: appSettings.browserIdleMinutes })}
              </option>
            </Show>
            <For each={BROWSER_IDLE_MINUTE_PRESETS}>
              {(mins) => (
                <option value={String(mins)}>
                  {mins === 0
                    ? t("settings.browserIdleNeverOption")
                    : mins === 30
                      ? t("settings.browserIdleDefaultOption", { minutes: mins })
                      : t("settings.browserIdleMinutesOption", { minutes: mins })}
                </option>
              )}
            </For>
          </select>
        </SettingRow>

        <details class="group/rtpaths">
          <summary class="flex cursor-pointer list-none items-center gap-1.5 px-5 py-2.5 text-[12px] font-medium text-[var(--text-muted)] hover:text-[var(--text-primary)] [&::-webkit-details-marker]:hidden">
            <ChevronRight size={13} class="transition-transform group-open/rtpaths:rotate-90" />
            <span>{t("settings.runtimeAdvancedPaths")}</span>
          </summary>
          <div class="divide-y divide-[var(--border-subtle)]/55 border-t border-[var(--border-subtle)]/55">
            <SettingRow label={t("settings.runtimeBinaryLabel")}>
              <span
                class="max-w-[320px] truncate font-mono text-[13px] text-[var(--text-secondary)] selectable-text"
                title={sysInfo()?.executablePath}
              >
                {sysInfo()?.executablePath || "—"}
              </span>
            </SettingRow>

            <SettingRow label={t("settings.runtimeConfigPathLabel")}>
              <span
                class="max-w-[320px] truncate font-mono text-[13px] text-[var(--text-secondary)] selectable-text"
                title={sysInfo()?.userConfigPath}
              >
                {sysInfo()?.userConfigPath || "—"}
              </span>
            </SettingRow>

            <Show when={sysInfo()?.openCodeBinPath}>
              <SettingRow label={t("settings.runtimeExternalOpenCodeLabel")}>
                <span
                  class="max-w-[320px] truncate font-mono text-[13px] text-[var(--text-secondary)] selectable-text"
                  title={sysInfo()?.openCodeBinPath}
                >
                  {sysInfo()?.openCodeVersion
                    ? `${sysInfo()!.openCodeVersion} · ${sysInfo()!.openCodeBinPath}`
                    : sysInfo()?.openCodeBinPath}
                </span>
              </SettingRow>
            </Show>

            <SettingRow label={t("settings.runtimePlatformLabel")}>
              <span class="font-mono text-[13px] text-[var(--text-secondary)]">
                {sysInfo()
                  ? `${sysInfo()!.os}/${sysInfo()!.arch} (${sysInfo()!.goVersion})`
                  : "—"}
              </span>
            </SettingRow>
          </div>
        </details>
      </SettingGroup>

      {/* 3. Local Storage & Cleanup */}
      <StorageCleanupSection onToast={showToast} />

      {/* 4. Maintenance Actions */}
      <SettingGroup
        title={t("settings.sectionMaintenanceTitle")}
        tip={t("settings.sectionMaintenanceDesc")}
      >
        <div class="p-4 flex flex-wrap items-center gap-3">
          <button
            type="button"
            disabled={reloadingRuntime()}
            onClick={() => void onReloadRuntime()}
            class="inline-flex items-center gap-2 rounded-xl bg-[var(--accent-primary)] px-4 py-2 text-[13px] font-medium text-[var(--accent-foreground)] hover:opacity-90 transition-opacity cursor-pointer disabled:opacity-50 disabled:cursor-wait"
          >
            <Show when={reloadingRuntime()} fallback={<RefreshCw size={14} />}>
              <Spinner class="h-3.5 w-3.5" />
            </Show>
            {reloadingRuntime()
              ? t("settings.runtimeReloadingBtn")
              : t("settings.runtimeReloadBtn")}
          </button>

          <button
            type="button"
            onClick={() => {
              openProviderModal("providers");
            }}
            class="inline-flex items-center gap-2 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] hover:bg-[var(--bg-hover)] px-4 py-2 text-[13px] font-medium text-[var(--text-primary)] transition-colors cursor-pointer"
          >
            <KeyRound size={14} class="text-[var(--accent-primary)]" />
            {t("settings.manageModelsAndKeysBtn")}
          </button>

          <button
            type="button"
            onClick={() => void onClearTelemetry()}
            class="inline-flex items-center gap-2 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] hover:bg-[var(--bg-hover)] px-4 py-2 text-[13px] font-medium text-[var(--text-secondary)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
          >
            <Activity size={14} />
            {t("settings.resetTelemetryBtn")}
          </button>

          <button
            type="button"
            onClick={onResetSettings}
            class="inline-flex items-center gap-2 rounded-xl border border-[var(--danger-border)] bg-[var(--danger-surface)] px-4 py-2 text-[13px] font-medium text-[var(--danger-text)] hover:opacity-90 transition-opacity cursor-pointer"
          >
            <RotateCcw size={14} />
            {t("settings.resetSettingsBtn")}
          </button>
        </div>
      </SettingGroup>

      <Show when={actionToast()}>
        <div class="rounded-xl border border-[var(--ok-border)] bg-[var(--ok-surface)] px-4 py-2.5 text-[13px] text-[var(--ok-text)]">
          {actionToast()}
        </div>
      </Show>
    </div>
  );
}
