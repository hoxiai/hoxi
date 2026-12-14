// web/src/components/settings/MCPGuardAlertPanel.tsx
import { createSignal, For, onMount, Show } from "solid-js";
import { CheckCircle2, RotateCcw, ShieldAlert, ShieldCheck } from "lucide-solid";
import { t } from "../../i18n";
import {
  acceptMCPGuardAlert,
  errorMessageOf,
  loadMCPGuardStatus,
  mcpGuardAlerts,
  mcpGuardBaselines,
  resetMCPGuardBaseline,
} from "../../store/workspace";

export function MCPGuardAlertPanel(props: {
  onFeedback?: (next: { ok: boolean; text: string }) => void;
}) {
  const [busyServer, setBusyServer] = createSignal<string | null>(null);
  const [localMsg, setLocalMsg] = createSignal<{ ok: boolean; text: string } | null>(null);

  const report = (next: { ok: boolean; text: string }) => {
    setLocalMsg(next);
    props.onFeedback?.(next);
  };

  onMount(() => {
    void loadMCPGuardStatus().catch(() => {});
  });

  const onAccept = async (serverId: string) => {
    if (busyServer()) return;
    setBusyServer(serverId);
    try {
      await acceptMCPGuardAlert(serverId);
      report({
        ok: true,
        text: t("settings.mcpGuardAccepted", { server: serverId }),
      });
    } catch (err: unknown) {
      report({
        ok: false,
        text: errorMessageOf(err, t("common.error")),
      });
    } finally {
      setBusyServer(null);
    }
  };

  const onReset = async (serverId: string) => {
    if (busyServer()) return;
    setBusyServer(serverId);
    try {
      await resetMCPGuardBaseline(serverId);
      report({
        ok: true,
        text: t("settings.mcpGuardBaselineReset", { server: serverId }),
      });
    } catch (err: unknown) {
      report({
        ok: false,
        text: errorMessageOf(err, t("common.error")),
      });
    } finally {
      setBusyServer(null);
    }
  };

  return (
    <Show when={mcpGuardAlerts().length > 0 || mcpGuardBaselines().length > 0 || Boolean(localMsg())}>
      <div class="rounded-2xl border border-[var(--border-subtle)] bg-[var(--bg-panel)]/70 px-4 py-3 space-y-2.5">
        <Show when={mcpGuardAlerts().length > 0}>
          <div class="space-y-2">
            <div class="flex items-center gap-1.5 text-[12px] font-semibold text-[var(--danger-text)]">
              <ShieldAlert size={14} class="shrink-0" />
              <span>{t("settings.mcpGuardAlertTitle", { count: mcpGuardAlerts().length })}</span>
            </div>
            <For each={mcpGuardAlerts()}>
              {(alert) => (
                <div class="rounded-xl border border-[var(--danger-border)] bg-[var(--danger-surface)]/55 p-3 space-y-2">
                  <div class="flex items-center justify-between gap-2">
                    <span class="font-mono text-[12px] font-semibold text-[var(--danger-text)]">
                      {alert.serverId}
                    </span>
                    <button
                      type="button"
                      disabled={busyServer() === alert.serverId}
                      onClick={() => void onAccept(alert.serverId)}
                      class="inline-flex items-center gap-1 rounded-lg bg-[var(--accent-primary)] px-2.5 py-1 text-[11.5px] font-medium text-[var(--accent-foreground)] disabled:opacity-40 cursor-pointer"
                    >
                      <CheckCircle2 size={12} />
                      <span>{t("settings.mcpGuardAcceptBtn")}</span>
                    </button>
                  </div>
                  <div class="space-y-1.5">
                    <For each={alert.changes}>
                      {(ch) => (
                        <div class="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)]/85 px-2.5 py-1.5 text-[11.5px] space-y-1">
                          <div class="flex items-center gap-1.5">
                            <span class="font-mono font-semibold text-[var(--text-primary)]">{ch.toolName}</span>
                            <span class="rounded bg-[var(--bg-inset)] px-1.5 py-0.5 text-[10px] uppercase text-[var(--text-secondary)]">
                              {ch.kind}
                            </span>
                            <Show when={ch.schemaChanged}>
                              <span class="rounded bg-[var(--danger-surface)] px-1.5 py-0.5 text-[10px] font-medium text-[var(--danger-text)]">
                                {t("settings.mcpGuardSchemaChangedBadge")}
                              </span>
                            </Show>
                          </div>
                          <Show when={ch.oldDescription && ch.oldDescription !== ch.newDescription}>
                            <div class="font-mono text-[11px] text-[var(--danger-text)] line-through opacity-85 break-words">
                              {ch.oldDescription}
                            </div>
                          </Show>
                          <Show when={ch.newDescription && ch.oldDescription !== ch.newDescription}>
                            <div class="font-mono text-[11px] text-[var(--ok-text)] break-words">
                              {ch.newDescription}
                            </div>
                          </Show>
                        </div>
                      )}
                    </For>
                  </div>
                </div>
              )}
            </For>
          </div>
        </Show>

        <Show when={mcpGuardBaselines().length > 0}>
          <div class="space-y-1">
            <div class="flex items-center gap-1.5 text-[11.5px] font-medium text-[var(--text-secondary)]">
              <ShieldCheck size={13} class="text-[var(--ok-text)] shrink-0" />
              <span>{t("settings.mcpGuardBaselinesTitle")}</span>
            </div>
            <div class="flex flex-wrap gap-1.5">
              <For each={mcpGuardBaselines()}>
                {(base) => (
                  <span class="inline-flex items-center gap-1.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-inset)]/60 px-2 py-0.5 text-[11px] text-[var(--text-secondary)]">
                    <span class="font-mono font-medium text-[var(--text-primary)]">{base.serverId}</span>
                    <span>{t("settings.mcpGuardToolCount", { count: base.toolCount })}</span>
                    <button
                      type="button"
                      disabled={busyServer() === base.serverId}
                      onClick={() => void onReset(base.serverId)}
                      title={t("settings.mcpGuardResetBtn")}
                      aria-label={t("settings.mcpGuardResetBtn")}
                      class="text-[var(--text-muted)] hover:text-[var(--danger-text)] cursor-pointer"
                    >
                      <RotateCcw size={11} />
                    </button>
                  </span>
                )}
              </For>
            </div>
          </div>
        </Show>
        <Show when={localMsg()}>
          {(msg) => (
            <div
              class={`rounded-xl border px-3 py-1.5 text-[11.5px] ${
                msg().ok
                  ? "border-[var(--ok-border)] bg-[var(--ok-surface)] text-[var(--ok-text)]"
                  : "border-[var(--danger-border)] bg-[var(--danger-surface)] text-[var(--danger-text)]"
              }`}
            >
              {msg().text}
            </div>
          )}
        </Show>
      </div>
    </Show>
  );
}
