import { createEffect, createMemo, createSignal, For, onCleanup, Show } from "solid-js";
import { Monitor, Pause, Play, Square } from "lucide-solid";
import {
  applyDesktopIntent,
  bumpComputerGrantRevision,
  computerProjectName,
  computerSessionTitle,
  createActiveComputerGrantsMonitor,
  pauseComputerGrant,
  primaryComputerGrant,
  stopAllComputerControl,
  workspace,
  type ComputerGrant,
} from "../../store/workspace";
import { t } from "../../i18n";
import { computerModeLabel, computerStatusLabel } from "./computer-activity";

function Owner(props: { grant: ComputerGrant }) {
  return (
    <span class="flex min-w-0 items-center gap-1.5">
      <bdi class="max-w-[58%] truncate font-semibold">{computerProjectName(props.grant)}</bdi>
      <span class="shrink-0 text-[var(--text-muted)]">→</span>
      <bdi class="truncate">{props.grant.app.name}</bdi>
    </span>
  );
}

export default function ComputerActivityPill() {
  const grants = createActiveComputerGrantsMonitor();
  const primary = createMemo(() => primaryComputerGrant(grants()));
  const visible = createMemo(() => {
    const g = primary();
    if (!g) return false;
    return grants().length > 1 || !workspace.inspectorOpen || workspace.inspectorTab !== "computer" ||
      g.scope.sessionID !== workspace.activeSessionID || g.inFlight || g.yieldingToUser;
  });
  const [pending, setPending] = createSignal(false);
  const [stopping, setStopping] = createSignal(false);
  const [failed, setFailed] = createSignal(false);
  const [expanded, setExpanded] = createSignal(false);
  const [hover, setHover] = createSignal(false);
  const showingDetails = () => expanded() || hover();
  let root: HTMLDivElement | undefined;
  const close = () => {
    setExpanded(false);
    setHover(false);
  };
  createEffect(() => {
    if (!visible()) {
      close();
      setFailed(false);
      return;
    }
    if (!showingDetails() && !failed()) return;
    const dismiss = () => { close(); setFailed(false); };
    const outside = (ev: PointerEvent) => { if (!root?.contains(ev.target as Node)) dismiss(); };
    const escape = (ev: KeyboardEvent) => { if (ev.key === "Escape") dismiss(); };
    document.addEventListener("pointerdown", outside);
    document.addEventListener("keydown", escape);
    onCleanup(() => {
      document.removeEventListener("pointerdown", outside);
      document.removeEventListener("keydown", escape);
    });
  });

  function inspect(g: ComputerGrant) {
    close();
    applyDesktopIntent({ action: "open-computer", ...g.scope });
  }

  async function update(g?: ComputerGrant) {
    if (stopping() || (g && pending())) return;
    const setBusy = g ? setPending : setStopping;
    setBusy(true);
    setFailed(false);
    try {
      if (g) await pauseComputerGrant(g);
      else await stopAllComputerControl();
    } catch {
      if (!g || grants().some((item) => item.scope.sessionID === g.scope.sessionID && item.app.id === g.app.id)) {
        setFailed(true);
      }
      bumpComputerGrantRevision();
    } finally {
      setBusy(false);
    }
  }

  const Controls = (props: { grant: ComputerGrant }) => (
    <div class="flex shrink-0 items-center gap-1 border-l border-[var(--border-subtle)] pl-2">
      <button
        type="button"
        class="cursor-pointer rounded-md px-1.5 py-1 text-[11px] font-medium text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]"
        title={t("computer.locateSession", { name: computerSessionTitle(props.grant) })}
        onClick={() => inspect(props.grant)}
      >
        {t("computer.activityPillInspect")}
      </button>
      <button
        type="button"
        disabled={pending() || stopping()}
        class="inline-flex h-6 w-6 cursor-pointer items-center justify-center rounded-md text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] disabled:opacity-40"
        title={t(props.grant.paused ? "computer.resume" : "computer.pause")}
        aria-label={`${t(props.grant.paused ? "computer.resume" : "computer.pause")} · ${computerProjectName(props.grant)} → ${props.grant.app.name}`}
        onClick={() => void update(props.grant)}
      >
        <Show when={props.grant.paused} fallback={<Pause size={12} />}><Play size={12} /></Show>
      </button>
    </div>
  );

  return (
    <Show when={visible() && primary()}>
      {(grant) => (
        <div
          ref={root}
          class="fixed bottom-4 right-4 z-40 max-w-[calc(100vw-2rem)] text-[11.5px] text-[var(--text-primary)]"
          onMouseLeave={() => setHover(false)}
        >
          <Show when={showingDetails() || failed()}>
            <div class="absolute bottom-full right-0 w-[min(420px,calc(100vw-2rem))] pb-2">
              <div class="max-h-[50vh] overflow-y-auto rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] p-1.5 shadow-lg">
                <Show when={failed()}>
                  <div role="alert" class="px-2 py-1 text-[var(--danger-text)]">{t("computer.controlFailed")}</div>
                </Show>
                <Show when={showingDetails()}>
                  <For each={expanded() ? grants() : [grant()]}>
                    {(item) => (
                      <div class="flex items-center gap-2 rounded-lg px-2 py-1.5 hover:bg-[var(--bg-hover)]">
                        <button
                          type="button"
                          class="min-w-0 flex-1 cursor-pointer space-y-0.5 text-left"
                          title={t("computer.locateSession", { name: computerSessionTitle(item) })}
                          onClick={() => inspect(item)}
                        >
                          <Owner grant={item} />
                          <span class="block truncate text-[var(--text-muted)]">{t("computer.ownerSession", { name: computerSessionTitle(item) })}</span>
                          <span class="block truncate text-[11px] text-[var(--text-secondary)]">
                            {computerModeLabel(item)} · {computerStatusLabel(item)}
                          </span>
                        </button>
                        <Controls grant={item} />
                      </div>
                    )}
                  </For>
                </Show>
              </div>
            </div>
          </Show>
          <div class="flex items-center gap-2 rounded-full border border-[var(--border-subtle)] bg-[var(--bg-panel)]/95 px-3 py-1.5 shadow-lg backdrop-blur-md">
            <button
              type="button"
              class="flex min-w-0 cursor-pointer items-center gap-1.5 text-left"
              aria-expanded={showingDetails()}
              onMouseEnter={() => setHover(true)}
              onClick={() => expanded() ? close() : setExpanded(true)}
            >
              <Monitor size={14} class={`shrink-0 ${grant().paused || grant().yieldingToUser || grant().blockedAction ? "text-[var(--warn-text)]" : grant().inFlight ? "animate-pulse text-[var(--accent-primary)]" : "text-[var(--ok-text)]"}`} />
              <span role="status" class="flex min-w-0 items-center gap-2 max-[600px]:flex-col max-[600px]:items-start max-[600px]:gap-0">
                <span class="min-w-0 max-w-[240px] max-[600px]:max-w-full"><Owner grant={grant()} /></span>
                <span class="max-w-[150px] truncate text-[11px] text-[var(--text-muted)] max-[600px]:max-w-full">
                  <Show when={!grant().inFlight && !grant().yieldingToUser && !grant().paused && !grant().blockedAction}>
                    {computerModeLabel(grant())} ·{" "}
                  </Show>
                  {computerStatusLabel(grant())}
                </span>
              </span>
            </button>
            <Show when={grants().length > 1}>
              <button
                type="button"
                class="shrink-0 cursor-pointer rounded bg-[var(--bg-inset)] px-1.5 py-0.5 text-[11px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]"
                aria-expanded={expanded()}
                title={t("computer.allGrants")}
                aria-label={t("computer.activityPillCount", { count: grants().length - 1 })}
                onClick={() => expanded() ? close() : setExpanded(true)}
              >+{grants().length - 1}</button>
            </Show>
            <Show when={!grant().paused && grant().killSwitchArmed}>
              <span class="shrink-0 rounded bg-[var(--bg-inset)] px-1.5 py-0.5 font-mono text-[10px] text-[var(--text-muted)] max-[520px]:hidden" title={t("computer.killSwitchHint")}>
                {t("computer.killSwitchBadge")}
              </span>
            </Show>
            {/* Replace the buttons if the owner changes between pointer-down and click. */}
            <Show keyed when={grant().controlID || JSON.stringify([grant().scope, grant().app.id, grant().paused])}>
              {(_id: string) => <Controls grant={grant()} />}
            </Show>
            <button
              type="button"
              disabled={stopping()}
              class="inline-flex shrink-0 cursor-pointer items-center gap-1 rounded-md bg-[var(--danger-surface)] px-2 py-1 text-[11px] font-medium text-[var(--danger-text)] hover:opacity-90 disabled:opacity-40"
              title={t("computer.stopAllTitle")}
              onClick={() => void update()}
            >
              <Square size={8} class="fill-current" />{t("computer.stopAll")}
            </button>
          </div>
        </div>
      )}
    </Show>
  );
}
