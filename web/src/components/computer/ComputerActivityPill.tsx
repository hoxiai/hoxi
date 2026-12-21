import { createMemo, createSignal, Show } from "solid-js";
import { Monitor, Pause, Play, Square } from "lucide-solid";
import {
  createActiveComputerGrantsMonitor,
  pauseComputerGrant,
  setWorkspace,
  stopAllComputerControl,
  workspace,
} from "../../store/workspace";
import { t } from "../../i18n";

export default function ComputerActivityPill() {
  const grants = createActiveComputerGrantsMonitor();
  const [pendingAction, setPendingAction] = createSignal(false);

  const primaryGrant = createMemo(() => {
    const list = grants();
    if (!list.length) return null;
    return (
      list.find((g) => g.yieldingToUser) ??
      list.find((g) => g.inFlight) ??
      list.find((g) => !g.paused && g.blockedAction) ??
      list.find((g) => g.scope.sessionID === workspace.activeSessionID) ??
      list[0]
    );
  });

  const inspectorShowingCurrent = createMemo(() => {
    const g = primaryGrant();
    if (!g) return false;
    return (
      workspace.inspectorOpen &&
      workspace.inspectorTab === "computer" &&
      g.scope.sessionID === workspace.activeSessionID &&
      !g.inFlight &&
      !g.yieldingToUser
    );
  });

  const visible = createMemo(() => Boolean(primaryGrant()) && !inspectorShowingCurrent());

  const modeBadge = createMemo(() => {
    const g = primaryGrant();
    if (!g) return "";
    if (g.paused) return t("computer.paused");
    if (g.yieldingToUser) return t("computer.statusYielding");
    if (g.inFlight && g.inFlightAction) {
      return t("computer.statusRunningAction", { action: g.inFlightAction });
    }
    if (g.blockedAction) return t("computer.blockedBadge", { action: g.blockedAction });
    const mode = g.executionMode ?? "auto";
    if (mode === "background") return t("computer.modeBackground");
    if (mode === "foreground") return t("computer.modeForeground");
    return t("computer.modeAuto");
  });

  return (
    <Show when={visible() ? primaryGrant() : null}>
      {(grant) => (
        <div
          role="status"
          aria-live="polite"
          class="fixed bottom-4 right-4 z-40 flex items-center gap-2 rounded-full border border-[var(--border-subtle)] bg-[var(--bg-panel)]/95 px-3 py-1.5 text-[11.5px] text-[var(--text-primary)] shadow-lg backdrop-blur-md"
        >
          <span
            class={`inline-block h-2 w-2 rounded-full shrink-0 ${
              grant().paused
                ? "bg-[var(--warn-text)]"
                : grant().yieldingToUser
                  ? "bg-[var(--warn-text)] animate-pulse"
                  : grant().inFlight
                    ? "bg-[var(--accent-primary)] animate-pulse"
                    : "bg-[var(--ok-text)]"
            }`}
          />
          <Monitor size={13} class="text-[var(--text-muted)] shrink-0" />
          <span class="max-w-[140px] truncate font-semibold">{grant().app.name}</span>
          <span class="text-[11px] text-[var(--text-muted)] whitespace-nowrap">{modeBadge()}</span>
          <Show when={grants().length > 1}>
            <span class="rounded bg-[var(--bg-inset)] px-1.5 py-0.5 text-[10px] text-[var(--text-muted)]">
              {t("computer.activityPillCount", { count: grants().length - 1 })}
            </span>
          </Show>
          <Show when={!grant().paused && grant().killSwitchArmed}>
            <span
              class="rounded bg-[var(--bg-inset)] px-1.5 py-0.5 font-mono text-[10px] text-[var(--text-muted)]"
              title={t("computer.killSwitchHint")}
            >
              {t("computer.killSwitchBadge")}
            </span>
          </Show>

          <div class="ml-1 flex items-center gap-1 border-l border-[var(--border-subtle)] pl-2">
            <button
              type="button"
              class="rounded-md px-1.5 py-0.5 text-[11px] font-medium text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
              onClick={() => setWorkspace({ inspectorOpen: true, inspectorTab: "computer" })}
            >
              {t("computer.activityPillInspect")}
            </button>
            <button
              type="button"
              disabled={pendingAction()}
              class="inline-flex h-6 w-6 items-center justify-center rounded-md text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] disabled:opacity-40 transition-colors cursor-pointer"
              title={t(grant().paused ? "computer.resume" : "computer.pause")}
              aria-label={t(grant().paused ? "computer.resume" : "computer.pause")}
              onClick={() => {
                if (pendingAction()) return;
                setPendingAction(true);
                void pauseComputerGrant(grant().scope, !grant().paused)
                  .catch(() => {})
                  .finally(() => setPendingAction(false));
              }}
            >
              <Show when={grant().paused} fallback={<Pause size={12} />}>
                <Play size={12} />
              </Show>
            </button>
            <button
              type="button"
              disabled={pendingAction()}
              class="inline-flex items-center gap-1 rounded-md bg-[var(--danger-surface)] px-2 py-0.5 text-[11px] font-medium text-[var(--danger-text)] hover:opacity-90 disabled:opacity-40 transition-opacity cursor-pointer"
              title={t("computer.stopAllTitle")}
              onClick={() => {
                if (pendingAction()) return;
                setPendingAction(true);
                void stopAllComputerControl()
                  .catch(() => {})
                  .finally(() => setPendingAction(false));
              }}
            >
              <Square size={8} class="fill-current" />
              <span>{t("computer.stopAll")}</span>
            </button>
          </div>
        </div>
      )}
    </Show>
  );
}
