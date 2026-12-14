// web/src/components/settings/SettingsGeneralChatTabs.tsx
import { createSignal, For, onMount, Show } from "solid-js";
import {
  Bell,
  CheckCircle2,
  ChevronRight,
  CornerDownLeft,
  ExternalLink,
  Globe,
  Monitor,
  Moon,
  Palette,
  RotateCcw,
  ShieldAlert,
  Sparkles,
  Sun,
  Terminal as TerminalIcon,
  Timer,
  Type,
  Volume2,
} from "lucide-solid";
import {
  appSettings,
  AUTO_ARCHIVE_DAY_PRESETS,
  DEFAULT_AUTO_ARCHIVE_DAYS,
  desktopNotificationPermission,
  openNotificationSystemSettings,
  playNotificationSound,
  refreshDesktopNotificationPermission,
  requestDesktopNotificationPermission,
  sendDesktopNotification,
  updateAppSetting,
  type ColorScheme,
  type FontScale,
  type LinkOpenTarget,
  type ReasoningDisplayMode,
  type SendShortcutMode,
  type ThemeMode,
} from "../../store/workspace";
import { locale, setLocale, t } from "../../i18n";
import {
  SegmentedPills,
  SettingGroup,
  SettingRow,
  ToggleSwitch,
} from "./setting-controls";
import { CompanionSettingsSection } from "./CompanionSettingsSection";
import { WallpaperGlassSection } from "./WallpaperGlassSection";

export function GeneralAppearanceTab() {
  return (
    <div class="space-y-6">
      {/* 1. Appearance & Language Group */}
      <SettingGroup>
        <SettingRow
          icon={Globe}
          label={t("settings.sectionLanguageTitle")}
          tip={t("settings.sectionLanguageDesc")}
        >
          <SegmentedPills
            value={locale()}
            options={[
              {
                id: "en-US",
                label: () => t("settings.langEnLabel"),
                tip: () => t("settings.langEnDesc"),
              },
              {
                id: "zh-CN",
                label: () => t("settings.langZhLabel"),
                tip: () => t("settings.langZhDesc"),
              },
            ]}
            onChange={(val) => setLocale(val)}
          />
        </SettingRow>

        <SettingRow
          icon={Sun}
          label={t("settings.sectionThemeTitle")}
          tip={t("settings.sectionThemeDesc")}
        >
          <SegmentedPills<ThemeMode>
            value={appSettings.themeMode}
            options={[
              {
                id: "light",
                label: () => t("settings.themeLight"),
                tip: () => t("settings.themeLightDesc"),
                icon: Sun,
              },
              {
                id: "dark",
                label: () => t("settings.themeDark"),
                tip: () => t("settings.themeDarkDesc"),
                icon: Moon,
              },
              {
                id: "system",
                label: () => t("settings.themeSystem"),
                tip: () => t("settings.themeSystemDesc"),
                icon: Monitor,
              },
            ]}
            onChange={(val) => updateAppSetting("themeMode", val)}
          />
        </SettingRow>

        <SettingRow
          icon={Palette}
          label={t("settings.sectionColorSchemeTitle")}
          tip={t("settings.sectionColorSchemeDesc")}
        >
          <div class="flex flex-wrap justify-end gap-1 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-inset)] p-1 max-w-xl">
            <For
              each={[
                { id: "blue" as ColorScheme, label: () => t("settings.colorSchemeBlue"), dot: "#2563eb" },
                { id: "studio" as ColorScheme, label: () => t("settings.colorSchemeStudio"), dot: "#3f3f46" },
                { id: "classic" as ColorScheme, label: () => t("settings.colorSchemeClassic"), dot: "#52525b" },
                { id: "warm" as ColorScheme, label: () => t("settings.colorSchemeWarm"), dot: "#b45309" },
                { id: "midnight" as ColorScheme, label: () => t("settings.colorSchemeMidnight"), dot: "#6366f1" },
                { id: "sakura" as ColorScheme, label: () => t("settings.colorSchemeSakura"), dot: "#ec4899" },
                { id: "cyber" as ColorScheme, label: () => t("settings.colorSchemeCyber"), dot: "#a855f7" },
                { id: "obsidian" as ColorScheme, label: () => t("settings.colorSchemeObsidian"), dot: "#f59e0b" },
              ]}
            >
              {(opt) => (
                <button
                  type="button"
                  onClick={() => updateAppSetting("colorScheme", opt.id)}
                  class={`hoxi-press inline-flex items-center gap-1.5 rounded-lg px-2.5 py-1.5 text-[12.5px] font-medium cursor-pointer ${
                    appSettings.colorScheme === opt.id
                      ? "bg-[var(--bg-panel)] text-[var(--accent-primary)] shadow-2xs"
                      : "text-[var(--text-muted)] hover:text-[var(--text-primary)]"
                  }`}
                >
                  <span
                    class="h-2 w-2 rounded-full shrink-0"
                    style={{ background: opt.dot }}
                  />
                  <span>{opt.label()}</span>
                </button>
              )}
            </For>
          </div>
        </SettingRow>

        <SettingRow
          icon={Type}
          label={t("settings.sectionFontScaleTitle")}
          tip={t("settings.sectionFontScaleDesc")}
        >
          <SegmentedPills<FontScale>
            value={appSettings.fontScale}
            options={[
              { id: "compact", label: () => t("settings.fontCompact") },
              { id: "default", label: () => t("settings.fontDefault") },
              { id: "comfortable", label: () => t("settings.fontComfortable") },
              { id: "large", label: () => t("settings.fontLarge") },
            ]}
            onChange={(val) => updateAppSetting("fontScale", val)}
          />
        </SettingRow>
      </SettingGroup>

      <WallpaperGlassSection />

      <CompanionSettingsSection />

      {/* 2. Terminal Appearance */}
      <SettingGroup
        title={t("settings.sectionTerminalTitle")}
        tip={t("settings.sectionTerminalDesc")}
      >
        <SettingRow
          icon={TerminalIcon}
          label={t("settings.terminalFontSizeLabel")}
          tip={t("settings.terminalFontSizeDesc")}
        >
          <div class="inline-flex gap-0.5 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-inset)] p-1">
            <For each={[11, 12, 13, 14, 15, 16]}>
              {(sz) => (
                <button
                  type="button"
                  onClick={() => updateAppSetting("terminalFontSize", sz)}
                  class={`rounded-lg px-3 py-1 font-mono text-[13px] font-medium transition-colors cursor-pointer ${
                    appSettings.terminalFontSize === sz
                      ? "bg-[var(--bg-panel)] text-[var(--accent-primary)] shadow-2xs"
                      : "text-[var(--text-muted)] hover:text-[var(--text-primary)]"
                  }`}
                >
                  {sz}px
                </button>
              )}
            </For>
          </div>
        </SettingRow>

        <SettingRow
          label={t("settings.terminalCursorBlinkLabel")}
          tip={t("settings.terminalCursorBlinkDesc")}
        >
          <ToggleSwitch
            checked={appSettings.terminalCursorBlink}
            onChange={(val) => updateAppSetting("terminalCursorBlink", val)}
          />
        </SettingRow>
      </SettingGroup>

      {/* 3. Session History & Collapsible Thresholds */}
      <SettingGroup
        title={t("settings.sectionSidebarHistoryTitle")}
        tip={t("settings.sectionSidebarHistoryDesc")}
      >
        <SettingRow
          label={t("settings.sidebarAutoCollapseLabel")}
          tip={t("settings.sidebarAutoCollapseDesc")}
        >
          <ToggleSwitch
            checked={appSettings.sidebarAutoCollapse}
            onChange={(val) => updateAppSetting("sidebarAutoCollapse", val)}
          />
        </SettingRow>

        <Show when={appSettings.sidebarAutoCollapse}>
          <details class="group/thresholds">
            <summary class="flex cursor-pointer list-none items-center gap-1.5 px-5 py-2.5 text-[12px] font-medium text-[var(--text-muted)] hover:text-[var(--text-primary)] [&::-webkit-details-marker]:hidden">
              <ChevronRight size={13} class="transition-transform group-open/thresholds:rotate-90" />
              <span>{t("settings.sidebarAdvancedThresholds")}</span>
            </summary>
            <div class="divide-y divide-[var(--border-subtle)]/55 border-t border-[var(--border-subtle)]/55">
              <SettingRow
                label={t("settings.sidebarMinSessionsLabel")}
                tip={t("settings.sidebarMinSessionsDesc")}
              >
                <input
                  type="number"
                  min={1}
                  max={100}
                  step={1}
                  aria-label={t("settings.sidebarMinSessionsLabel")}
                  value={appSettings.sidebarMinSessions}
                  onChange={(ev) => {
                    const input = ev.currentTarget;
                    if (input.validity.valid && Number.isInteger(input.valueAsNumber)) {
                      updateAppSetting("sidebarMinSessions", input.valueAsNumber);
                    } else {
                      input.value = String(appSettings.sidebarMinSessions);
                    }
                  }}
                  class="w-24 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-3.5 py-2 text-[13px] text-[var(--text-primary)] outline-none focus:border-[var(--accent-primary)]"
                />
              </SettingRow>
              <SettingRow
                label={t("settings.sidebarRecentMinutesLabel")}
                tip={t("settings.sidebarRecentMinutesDesc")}
              >
                <input
                  type="number"
                  min={0}
                  max={10080}
                  step={1}
                  aria-label={t("settings.sidebarRecentMinutesLabel")}
                  value={appSettings.sidebarRecentMinutes}
                  onChange={(ev) => {
                    const input = ev.currentTarget;
                    if (input.validity.valid && Number.isInteger(input.valueAsNumber)) {
                      updateAppSetting("sidebarRecentMinutes", input.valueAsNumber);
                    } else {
                      input.value = String(appSettings.sidebarRecentMinutes);
                    }
                  }}
                  class="w-24 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-3.5 py-2 text-[13px] text-[var(--text-primary)] outline-none focus:border-[var(--accent-primary)]"
                />
              </SettingRow>
            </div>
          </details>
        </Show>

        <SettingRow
          label={t("settings.sidebarAutoArchiveLabel")}
          tip={t("settings.sidebarAutoArchiveDesc")}
        >
          <select
            aria-label={t("settings.sidebarAutoArchiveLabel")}
            value={String(appSettings.sidebarAutoArchiveDays)}
            onChange={(e) => {
              const next = Number(e.currentTarget.value);
              if (Number.isInteger(next) && next >= 0 && next <= 365) {
                updateAppSetting("sidebarAutoArchiveDays", next);
              }
            }}
            class="rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-3 py-1.5 text-[13px] font-medium text-[var(--text-primary)] outline-none focus:border-[var(--accent-primary)] cursor-pointer"
          >
            <Show
              when={!(AUTO_ARCHIVE_DAY_PRESETS as readonly number[]).includes(
                appSettings.sidebarAutoArchiveDays
              )}
            >
              <option value={String(appSettings.sidebarAutoArchiveDays)}>
                {appSettings.sidebarAutoArchiveDays === 1
                  ? t("settings.sidebarAutoArchiveOneDayOption")
                  : t("settings.sidebarAutoArchiveDaysOption", {
                      days: appSettings.sidebarAutoArchiveDays,
                    })}
              </option>
            </Show>
            <For each={AUTO_ARCHIVE_DAY_PRESETS}>
              {(days) => (
                <option value={String(days)}>
                  {days === 0
                    ? t("settings.sidebarAutoArchiveOffOption")
                    : days === DEFAULT_AUTO_ARCHIVE_DAYS
                      ? t("settings.sidebarAutoArchiveDefaultOption", { days })
                      : days === 1
                        ? t("settings.sidebarAutoArchiveOneDayOption")
                        : t("settings.sidebarAutoArchiveDaysOption", { days })}
                </option>
              )}
            </For>
          </select>
        </SettingRow>
      </SettingGroup>
    </div>
  );
}

export function ChatComposerTab() {
  const [permissionBusy, setPermissionBusy] = createSignal(false);

  onMount(() => {
    void refreshDesktopNotificationPermission();
  });

  const testNotificationSound = () => {
    playNotificationSound(true);
  };

  const testDesktopNotification = () => {
    sendDesktopNotification({
      title: "Hoxi",
      body: t("settings.desktopNotificationsDesc"),
    });
    void refreshDesktopNotificationPermission();
  };

  const askForPermission = async () => {
    setPermissionBusy(true);
    try {
      await requestDesktopNotificationPermission();
    } finally {
      setPermissionBusy(false);
    }
  };

  const permissionStatus = () => desktopNotificationPermission()?.status;

  const permissionLabel = () => {
    switch (permissionStatus()) {
      case "authorized":
        return t("settings.notificationPermissionAuthorized");
      case "provisional":
        return t("settings.notificationPermissionProvisional");
      case "denied":
        return t("settings.notificationPermissionDenied");
      case "notDetermined":
        return t("settings.notificationPermissionNotDetermined");
      case "unavailable":
        return t("settings.notificationPermissionUnavailable");
      default:
        return t("settings.notificationPermissionUnknown");
    }
  };

  const permissionTone = () => {
    const status = permissionStatus();
    if (status === "authorized" || status === "provisional") return "ok";
    if (status === "denied") return "bad";
    return "muted";
  };

  const showPermissionAction = () => {
    const status = permissionStatus();
    return status === "notDetermined" || status === "denied" || status === "unknown";
  };

  return (
    <div class="space-y-6">
      {/* 1. Composer & Stream Preferences */}
      <SettingGroup
        title={t("settings.sectionStreamPrefsTitle")}
      >
        <SettingRow
          icon={CornerDownLeft}
          label={t("settings.sectionSendShortcutTitle")}
          tip={t("settings.sectionSendShortcutDesc")}
        >
          <SegmentedPills<SendShortcutMode>
            value={appSettings.sendShortcut}
            options={[
              {
                id: "enter",
                label: () => "Enter",
                tip: () => t("settings.shortcutEnterDesc"),
              },
              {
                id: "mod-enter",
                label: () => "⌘/Ctrl + Enter",
                tip: () => t("settings.shortcutModEnterDesc"),
              },
            ]}
            onChange={(val) => updateAppSetting("sendShortcut", val)}
          />
        </SettingRow>

        <SettingRow
          icon={ExternalLink}
          label={t("settings.sectionLinkOpenTitle")}
          tip={t("settings.sectionLinkOpenDesc")}
        >
          <SegmentedPills<LinkOpenTarget>
            value={appSettings.linkOpenTarget}
            options={[
              {
                id: "external",
                label: () => t("settings.linkOpenExternal"),
                tip: () => t("settings.linkOpenExternalDesc"),
                icon: ExternalLink,
              },
              {
                id: "inspector",
                label: () => t("settings.linkOpenInspector"),
                tip: () => t("settings.linkOpenInspectorDesc"),
                icon: Globe,
              },
            ]}
            onChange={(val) => updateAppSetting("linkOpenTarget", val)}
          />
        </SettingRow>

        <SettingRow
          icon={Sparkles}
          label={t("settings.sectionReasoningTitle")}
          tip={t("settings.sectionReasoningDesc")}
        >
          <SegmentedPills<ReasoningDisplayMode>
            value={appSettings.reasoningDisplay}
            options={[
              {
                id: "auto-collapse",
                label: () => t("settings.reasoningAutoCollapse"),
                tip: () => t("settings.reasoningAutoCollapseDesc"),
              },
              {
                id: "expanded",
                label: () => t("settings.reasoningExpanded"),
                tip: () => t("settings.reasoningExpandedDesc"),
              },
              {
                id: "collapsed",
                label: () => t("settings.reasoningCollapsed"),
                tip: () => t("settings.reasoningCollapsedDesc"),
              },
            ]}
            onChange={(val) => updateAppSetting("reasoningDisplay", val)}
          />
        </SettingRow>

        <SettingRow
          label={t("settings.autoScrollLabel")}
          tip={t("settings.autoScrollDesc")}
        >
          <ToggleSwitch
            checked={appSettings.autoScrollStream}
            onChange={(val) => updateAppSetting("autoScrollStream", val)}
          />
        </SettingRow>

        <SettingRow
          icon={RotateCcw}
          label={t("settings.confirmRevertLabel")}
          tip={t("settings.confirmRevertDesc")}
        >
          <ToggleSwitch
            checked={appSettings.confirmBeforeRevert}
            onChange={(val) => updateAppSetting("confirmBeforeRevert", val)}
          />
        </SettingRow>
      </SettingGroup>

      {/* 2. Notifications & Alerts */}
      <SettingGroup
        title={t("settings.sectionNotificationsTitle")}
        tip={t("settings.sectionNotificationsDesc")}
      >
        <Show
          when={
            permissionStatus() !== undefined &&
            permissionStatus() !== "authorized" &&
            permissionStatus() !== "provisional"
          }
        >
          <SettingRow
            icon={ShieldAlert}
            label={t("settings.notificationPermissionLabel")}
            tip={t("settings.notificationPermissionDesc")}
          >
            <span
              class={`inline-flex items-center rounded-lg border px-2.5 py-1 text-[12px] font-medium ${
                permissionTone() === "ok"
                  ? "border-[var(--ok-border)] bg-[var(--ok-surface)] text-[var(--ok-text)]"
                  : permissionTone() === "bad"
                    ? "border-[var(--danger-border)] bg-[var(--danger-surface)] text-[var(--danger-text)]"
                    : "border-[var(--border-subtle)] bg-[var(--bg-panel)] text-[var(--text-muted)]"
              }`}
            >
              {permissionLabel()}
            </span>
            <Show when={permissionStatus() === "denied"}>
              <button
                type="button"
                onClick={() => openNotificationSystemSettings()}
                class="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-3 py-1 text-[13px] font-medium text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] transition-colors cursor-pointer"
              >
                {t("settings.openSystemSettingsBtn")}
              </button>
            </Show>
            <Show when={showPermissionAction() && permissionStatus() !== "denied"}>
              <button
                type="button"
                disabled={permissionBusy()}
                onClick={() => void askForPermission()}
                class="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-3 py-1 text-[13px] font-medium text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
              >
                {t("settings.requestPermissionBtn")}
              </button>
            </Show>
          </SettingRow>
        </Show>

        <SettingRow
          icon={Bell}
          label={t("settings.desktopNotificationsLabel")}
          tip={t("settings.desktopNotificationsDesc")}
        >
          <Show when={appSettings.desktopNotifications}>
            <button
              type="button"
              onClick={testDesktopNotification}
              class="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-3 py-1 text-[13px] font-medium text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] transition-colors cursor-pointer"
            >
              {t("settings.testNotificationBtn")}
            </button>
          </Show>
          <ToggleSwitch
            checked={appSettings.desktopNotifications}
            onChange={(val) => updateAppSetting("desktopNotifications", val)}
          />
        </SettingRow>

        <SettingRow
          icon={Volume2}
          label={t("settings.notificationSoundLabel")}
          tip={t("settings.notificationSoundDesc")}
        >
          <Show when={appSettings.notificationSound}>
            <button
              type="button"
              onClick={testNotificationSound}
              class="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-3 py-1 text-[13px] font-medium text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] transition-colors cursor-pointer"
            >
              {t("settings.testSoundBtn")}
            </button>
          </Show>
          <ToggleSwitch
            checked={appSettings.notificationSound}
            onChange={(val) => updateAppSetting("notificationSound", val)}
          />
        </SettingRow>

        <Show when={appSettings.desktopNotifications || appSettings.notificationSound}>
          <SettingRow
            icon={CheckCircle2}
            label={t("settings.notifyOnCompleteLabel")}
            tip={t("settings.notifyOnCompleteDesc")}
          >
            <ToggleSwitch
              checked={appSettings.notifyOnComplete}
              onChange={(val) => updateAppSetting("notifyOnComplete", val)}
            />
          </SettingRow>

          <SettingRow
            icon={ShieldAlert}
            label={t("settings.notifyOnAttentionLabel")}
            tip={t("settings.notifyOnAttentionDesc")}
          >
            <ToggleSwitch
              checked={appSettings.notifyOnAttention}
              onChange={(val) => updateAppSetting("notifyOnAttention", val)}
            />
          </SettingRow>

          <SettingRow
            icon={Timer}
            label={t("settings.notifyOnStallLabel")}
            tip={t("settings.notifyOnStallDesc")}
          >
            <ToggleSwitch
              checked={appSettings.notifyOnStall}
              onChange={(val) => updateAppSetting("notifyOnStall", val)}
            />
          </SettingRow>
        </Show>
      </SettingGroup>
    </div>
  );
}
