// web/src/components/models/LocalCliBridgeBanner.tsx
import { createMemo, createSignal, For, onMount, Show } from "solid-js";
import { ArrowRightLeft, Check, ChevronDown, RefreshCw, Sparkles, Terminal } from "lucide-solid";
import type { LocalCLIStatusItem } from "../../services/api";
import {
  closeSettingsModal,
  disconnectLocalCLIModel,
  ensureLocalCLIStatusLoaded,
  errorMessageOf,
  isQuotaTool,
  isRunnerAuthMode,
  localCLIStatusItems,
  openHandoffModal,
  syncLocalCLIModel,
  watchLocalCLIQuota,
} from "../../store/workspace";
import { t } from "../../i18n";
import { HelpTip } from "../settings/setting-controls";
import { LocalCliQuotaBadges, LocalQuotaRefresh } from "./LocalCliQuotaBadges";
import ProviderDisconnectButton from "./provider-disconnect-button";

let detectedToolsBannerCollapsed = false;

export default function LocalCliBridgeBanner() {
  const [loading, setLoading] = createSignal(localCLIStatusItems().length === 0);
  const [busyID, setBusyID] = createSignal<string | null>(null);
  const [disconnectingID, setDisconnectingID] = createSignal<string | null>(null);
  const [errorMsg, setErrorMsg] = createSignal<string | null>(null);
  const [bannerCollapsed, setBannerCollapsedSignal] = createSignal(detectedToolsBannerCollapsed);

  const tools = createMemo(() => localCLIStatusItems().filter((item) => item.installed));
  const connectedCount = createMemo(() => tools().filter((item) => item.connected).length);
  const quotaTools = createMemo(() => tools().map((item) => item.id).filter(isQuotaTool));
  watchLocalCLIQuota(quotaTools, () => true);

  const toggleBannerCollapsed = () => {
    const next = !bannerCollapsed();
    detectedToolsBannerCollapsed = next;
    setBannerCollapsedSignal(next);
  };

  onMount(() => {
    void ensureLocalCLIStatusLoaded(true).finally(() => setLoading(false));
  });

  const onImport = async (tool: LocalCLIStatusItem, overwrite = false) => {
    if (busyID() || disconnectingID()) return;
    setBusyID(tool.id);
    setErrorMsg(null);
    try {
      await syncLocalCLIModel(tool, overwrite ? { overwrite: true } : undefined);
    } catch (err) {
      setErrorMsg(errorMessageOf(err, t("common.error")));
    } finally {
      setBusyID(null);
    }
  };

  const onDisconnectTool = async (tool: LocalCLIStatusItem) => {
    if (busyID() || disconnectingID()) return;
    setDisconnectingID(tool.id);
    setErrorMsg(null);
    try {
      await disconnectLocalCLIModel(tool);
    } catch (err) {
      setErrorMsg(errorMessageOf(err, t("common.error")));
    } finally {
      setDisconnectingID(null);
    }
  };

  return (
    <>
      <Show when={loading() && tools().length === 0}>
        <div
          aria-busy="true"
          aria-live="polite"
          class="rounded-2xl border border-[var(--border-subtle)] bg-[var(--bg-elevated)]/70 p-4 space-y-3 animate-pulse select-none pointer-events-none"
        >
          <div class="flex items-center justify-between gap-3">
            <div class="flex items-center gap-2.5 min-w-0">
              <div class="h-8 w-8 shrink-0 rounded-xl bg-[var(--bg-hover)]" />
              <div class="min-w-0 space-y-1.5">
                <div class="h-3 w-24 rounded-md bg-[var(--bg-hover)]" />
                <div class="text-[12px] text-[var(--text-muted)]">
                  {t("leftNav.handoffCliBannerLoading")}
                </div>
              </div>
            </div>
            <div class="h-8 w-24 shrink-0 rounded-xl bg-[var(--bg-hover)]" />
          </div>

          <div class="grid grid-cols-3 gap-2.5">
            <For each={[0, 1, 2, 3, 4, 5]}>
              {() => (
                <div class="flex items-center justify-between gap-2 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-3 py-2">
                  <div class="min-w-0 space-y-1.5">
                    <div class="h-3 w-14 rounded-md bg-[var(--bg-hover)]" />
                    <div class="h-2.5 w-10 rounded-xs bg-[var(--bg-inset)]" />
                  </div>
                  <div class="h-6 w-16 shrink-0 rounded-lg bg-[var(--bg-inset)]" />
                </div>
              )}
            </For>
          </div>
        </div>
      </Show>

      <Show when={!loading() && tools().length > 0}>
        <div
          class={`rounded-2xl border border-[var(--border-subtle)] bg-[var(--bg-elevated)]/70 p-4 ${
            bannerCollapsed() ? "" : "space-y-3"
          }`}
        >
          <div class="flex items-center justify-between gap-3">
            <div class="flex items-center gap-2.5 min-w-0">
              <div class="flex h-8 w-8 shrink-0 items-center justify-center rounded-xl bg-[var(--accent-surface)] text-[var(--accent-primary)]">
                <Terminal size={15} />
              </div>
              <div class="flex items-center gap-2 min-w-0">
                <button
                  type="button"
                  aria-expanded={!bannerCollapsed()}
                  aria-label={bannerCollapsed() ? t("models.cliQuotaExpand") : t("models.cliQuotaCollapse")}
                  onClick={toggleBannerCollapsed}
                  class="inline-flex items-center gap-1.5 min-w-0 rounded-lg py-0.5 pr-1 text-left hover:text-[var(--accent-primary)] transition-colors cursor-pointer"
                >
                  <span class="text-[13px] font-semibold text-[var(--text-primary)] truncate">
                    {t("leftNav.handoffCliBannerTitle")}
                  </span>
                  <span class="rounded-full bg-[var(--bg-inset)] px-1.5 py-px font-mono text-[10px] font-medium text-[var(--text-muted)]">
                    {connectedCount()}/{tools().length}
                  </span>
                  <ChevronDown
                    size={13}
                    class={`shrink-0 text-[var(--text-muted)] transition-transform duration-150 ${
                      bannerCollapsed() ? "-rotate-90" : ""
                    }`}
                  />
                </button>
                <HelpTip text={t("leftNav.handoffCliBannerDesc")} />
                <LocalQuotaRefresh tools={quotaTools()} />
              </div>
            </div>

            <button
              type="button"
              onClick={() => {
                closeSettingsModal();
                openHandoffModal();
              }}
              class="shrink-0 inline-flex items-center gap-1.5 rounded-xl border border-[var(--accent-border)] bg-[var(--accent-surface)]/50 px-3 py-1.5 text-[12px] font-semibold text-[var(--accent-primary)] hover:bg-[var(--accent-surface)] transition-colors cursor-pointer"
            >
              <ArrowRightLeft size={13} />
              {t("leftNav.handoffBtn")}
            </button>
          </div>

          <Show when={!bannerCollapsed()}>
            <div class="grid grid-cols-[repeat(auto-fit,minmax(min(100%,260px),1fr))] items-start gap-2.5">
              <For each={tools()}>
                {(tool) => {
                  const isRunner = () => isRunnerAuthMode(tool.authMode);
                  return (
                    <div class="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-3 py-2">
                      <div class="min-w-0 space-y-1">
                        <div class="text-[12px] font-semibold text-[var(--text-primary)] truncate">
                          {tool.name}
                        </div>
                        <div class="text-[11px] font-mono text-[var(--text-muted)]">
                          {t("leftNav.handoffCliSessionsBadge", { count: tool.sessionCount })}
                        </div>
                      </div>

                      <Show
                        when={!isRunner() && !tool.connected && tool.authenticated}
                        fallback={
                          <Show
                            when={tool.connected}
                            fallback={
                              <Show when={tool.sessionCount > 0 || tool.authMode === "session-handoff"}>
                                <button
                                  type="button"
                                  onClick={() => {
                                    closeSettingsModal();
                                    openHandoffModal();
                                  }}
                                  class="inline-flex items-center gap-1 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-elevated)] px-2 py-1 text-[11px] font-medium text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] shrink-0 cursor-pointer"
                                >
                                  <ArrowRightLeft size={10} />
                                  {t("leftNav.handoffBtn")}
                                </button>
                              </Show>
                            }
                          >
                            <div class="flex items-center gap-1 shrink-0">
                              <span class="inline-flex items-center gap-1 rounded-full bg-[var(--ok-surface)] px-2 py-0.5 text-[11px] font-semibold text-[var(--ok-text)]">
                                <Check size={10} />
                                {t("leftNav.handoffCliConnected")}
                              </span>
                              <button
                                type="button"
                                disabled={Boolean(busyID() || disconnectingID())}
                                onClick={() => void onImport(tool, !isRunner())}
                                aria-label={isRunner() ? t("leftNav.handoffCliUseRunner") : t("leftNav.handoffCliReimportTooltip")}
                                class="inline-flex items-center rounded-md p-1 text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
                                title={
                                  isRunner()
                                    ? t("leftNav.handoffCliSyncModel")
                                    : t("leftNav.handoffCliReimportTooltip")
                                }
                              >
                                <RefreshCw
                                  size={11}
                                  class={busyID() === tool.id ? "animate-spin" : ""}
                                />
                                <Show when={tool.authMode === "codex-runner"}>
                                  <span class="ml-1 text-[11px] whitespace-nowrap">{t("leftNav.handoffCliUseRunner")}</span>
                                </Show>
                              </button>
                              <Show when={!isRunner()}>
                                <ProviderDisconnectButton
                                  providerName={tool.name}
                                  label={t("leftNav.handoffCliDisconnectBtn")}
                                  confirmTitle={t("leftNav.handoffCliDisconnectConfirmTitle", {
                                    name: tool.name,
                                  })}
                                  confirmBody={t("leftNav.handoffCliDisconnectConfirmBody")}
                                  disabled={Boolean(busyID())}
                                  loading={disconnectingID() === tool.id}
                                  onConfirm={() => void onDisconnectTool(tool)}
                                />
                              </Show>
                            </div>
                          </Show>
                        }
                      >
                        <button
                          type="button"
                          disabled={Boolean(busyID() || disconnectingID())}
                          onClick={() => void onImport(tool, false)}
                          class="inline-flex items-center gap-1 rounded-lg bg-[var(--accent-primary)] px-2.5 py-1 text-[11px] font-medium text-[var(--accent-foreground)] hover:opacity-90 shrink-0 cursor-pointer"
                        >
                          <Sparkles size={11} />
                          {busyID() === tool.id
                            ? t("leftNav.handoffCliImporting")
                            : t("leftNav.handoffCliImportBtn")}
                        </button>
                      </Show>
                      <div class="w-full empty:hidden">
                        <LocalCliQuotaBadges quota={tool.quota} providerID={tool.providerID} toolID={tool.id} collapsible />
                      </div>
                    </div>
                  );
                }}
              </For>
            </div>

            <Show when={errorMsg()}>
              <div class="rounded-lg border border-[var(--danger-border)] bg-[var(--danger-surface)]/40 px-3 py-1.5 text-[11px] text-[var(--danger-text)]">
                {errorMsg()}
              </div>
            </Show>
          </Show>
        </div>
      </Show>
    </>
  );
}
