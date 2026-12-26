// web/src/components/models/LocalCliQuotaBadges.tsx
import { createMemo, createSignal, For, Show } from "solid-js";
import { ChevronDown, RefreshCw } from "lucide-solid";
import type { LocalCLIQuotaSnapshot, LocalCLIQuotaTool, LocalCLIQuotaWindow } from "../../services/api";
import {
  formatCompactTokenCount,
  formatQuotaResetTime,
  getCandidateBreaker,
  isLocalQuotaLoading,
  isQuotaTool,
  loadLocalCLIQuota,
  localQuotaForProvider,
  localQuotaTool,
  localQuotaWindows,
  providerBreakers,
  quotaGroupsForModel,
  quotaNow,
} from "../../store/workspace";
import { t } from "../../i18n";
import { formatSimpleDateTime } from "../../i18n/format";

function formatCompactPercent(percent: number): number {
  if (percent <= 0) return 0;
  if (percent < 1) return 1;
  if (percent >= 100) return 100;
  return Math.round(percent);
}

function inlineQuotaToneClass(remPercent: number | undefined): string {
  const rem = Number(remPercent ?? 100);
  if (rem <= 10) {
    return "rounded bg-[var(--danger-surface)] px-1 py-px text-[10px] font-medium text-[var(--danger-text)]";
  }
  if (rem < 30) {
    return "text-[10.5px] font-medium text-[var(--warn-text)]";
  }
  return "text-[10.5px] text-[var(--text-muted)]";
}

function barWindowToneClass(remPercent: number | undefined): string {
  const rem = Number(remPercent ?? 100);
  if (rem <= 10) {
    return "rounded bg-[var(--danger-surface)] px-1 py-px font-medium text-[var(--danger-text)]";
  }
  if (rem < 30) {
    return "font-medium text-[var(--warn-text)]";
  }
  return "text-[var(--text-secondary)]";
}

function quotaToneClass(remPercent: number | undefined): string {
  const rem = Number(remPercent ?? 100);
  if (rem <= 10) {
    return "border-[var(--danger-border)] bg-[var(--danger-surface)] text-[var(--danger-text)]";
  }
  if (rem < 30) {
    return "border-[var(--warn-border)] bg-[var(--warn-surface)] text-[var(--warn-text)]";
  }
  return "border-[var(--ok-border)] bg-[var(--ok-surface)] text-[var(--ok-text)]";
}

function quotaTextToneClass(remPercent: number | undefined): string {
  const rem = Number(remPercent ?? 100);
  if (rem <= 10) return "text-[var(--danger-text)]";
  if (rem < 30) return "text-[var(--warn-text)]";
  return "text-[var(--text-primary)]";
}

function quotaBarClass(remPercent: number | undefined): string {
  const rem = Number(remPercent ?? 100);
  if (rem <= 10) return "bg-[var(--status-danger)]";
  if (rem < 30) return "bg-[var(--status-warning)]";
  return "bg-[var(--status-success)]";
}

function windowLabel(w: LocalCLIQuotaWindow) {
  const m = w.windowMinutes || 0;
  if (!m) return "";
  if (m === 10080) return t("models.cliQuotaWeek");
  return m % 60 === 0 ? `${m / 60}h` : `${m}m`;
}

function windowText(w: LocalCLIQuotaWindow) {
  if (!w.windowMinutes) return t("models.cliQuotaRemaining", { percent: w.remainingPercent! });
  return t("models.cliQuotaWindow", { window: windowLabel(w), percent: w.remainingPercent! });
}

function compactWindowText(w: LocalCLIQuotaWindow, bareWhenNoWindow = false) {
  const pct = formatCompactPercent(w.remainingPercent!);
  const label = windowLabel(w);
  if (!label) {
    return bareWhenNoWindow ? `${pct}%` : t("models.cliQuotaRemaining", { percent: pct });
  }
  return `${label} ${pct}%`;
}

function resetText(w: LocalCLIQuotaWindow) {
  const time = formatQuotaResetTime(w.resetsAt, quotaNow());
  return time ? t("models.cliQuotaWindowResetsAt", { time }) : "";
}

function resolveActiveCooldownReset(providerID: string | undefined, modelID?: string): string {
  const pid = (providerID || "").trim();
  if (!pid) return "";
  const mid = (modelID || "").trim();
  if (mid) {
    const snap = getCandidateBreaker(pid, mid);
    if (
      snap?.open &&
      snap.openUntil &&
      snap.openUntil > quotaNow() &&
      (snap.lastClass === "quota" || snap.lastClass === "rate_limit")
    ) {
      return formatQuotaResetTime(snap.openUntil);
    }
    return "";
  }
  const all = providerBreakers();
  const now = quotaNow();
  let earliest = 0;
  for (const snap of Object.values(all)) {
    if (
      snap?.providerID === pid &&
      snap.open &&
      snap.openUntil &&
      snap.openUntil > now &&
      (snap.lastClass === "quota" || snap.lastClass === "rate_limit")
    ) {
      if (earliest === 0 || snap.openUntil < earliest) {
        earliest = snap.openUntil;
      }
    }
  }
  return earliest > 0 ? formatQuotaResetTime(earliest) : "";
}

export function LocalQuotaRefresh(props: { tools: LocalCLIQuotaTool[] }) {
  const loading = () => props.tools.some(isLocalQuotaLoading);
  return (
    <Show when={props.tools.length}>
      <button
        type="button"
        title={t("models.cliQuotaRefreshHint")}
        aria-busy={loading()}
        disabled={loading()}
        onClick={() => props.tools.forEach((id) => void loadLocalCLIQuota(id, true))}
        class="inline-flex shrink-0 items-center gap-1 rounded-lg px-2 py-1 text-[11px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] disabled:opacity-70 cursor-pointer"
      >
        <RefreshCw size={11} class={loading() ? "animate-spin" : ""} />
        {t("models.cliQuotaRefresh")}
      </button>
    </Show>
  );
}

// Cross-provider picker rows show only the tightest live quota window in a
// quiet inline format; full windows and reset times stay in tooltips and details.
export function LocalQuotaSummary(props: {
  providerID: string;
  modelID: string;
  separated?: boolean;
}) {
  const tool = () => localQuotaTool(props.providerID);
  const windows = createMemo(() => {
    const q = localQuotaForProvider(props.providerID);
    return quotaGroupsForModel(q, props.modelID).flatMap((g) => localQuotaWindows(g, quotaNow()));
  });
  const tightest = createMemo(() => tightestWindow(windows()));
  const tooltip = () =>
    windows()
      .map((w) => [windowText(w), resetText(w)].filter(Boolean).join(" · "))
      .join("\n");
  return (
    <Show
      when={tightest()}
      fallback={
        <Show when={tool()}>
          {(id) => (
            <>
              <Show when={props.separated}>
                <span class="shrink-0 text-[var(--text-faint)]" aria-hidden="true">·</span>
              </Show>
              <span
                data-inline-quota=""
                class="shrink-0 text-[10.5px] text-[var(--text-faint)]"
                title={t("models.cliQuotaRefreshHint")}
              >
                {t(isLocalQuotaLoading(id()) ? "models.cliQuotaLoading" : "models.cliQuotaUnknown")}
              </span>
            </>
          )}
        </Show>
      }
    >
      {(w) => (
        <>
          <Show when={props.separated}>
            <span class="shrink-0 text-[var(--text-faint)]" aria-hidden="true">·</span>
          </Show>
          <span
            data-inline-quota=""
            class={`shrink-0 whitespace-nowrap tabular-nums ${inlineQuotaToneClass(w().remainingPercent)}`}
            title={tooltip()}
            aria-label={tooltip()}
          >
            {compactWindowText(w())}
          </span>
        </>
      )}
    </Show>
  );
}

function groupResetText(windows: LocalCLIQuotaWindow[]): string {
  const tightest = tightestWindow(windows);
  if (tightest) {
    const text = resetText(tightest);
    if (text) return text;
  }
  for (const w of windows) {
    const text = resetText(w);
    if (text) return text;
  }
  return "";
}

// Single-provider picker rails show shared pool quotas once at the top instead
// of repeating identical badges on every model row.
export function LocalProviderQuotaBar(props: {
  providerID: string;
  modelIDs?: string[];
}) {
  const tool = () => localQuotaTool(props.providerID);
  const loading = () => Boolean(tool() && isLocalQuotaLoading(tool()!));
  const live = () => localQuotaForProvider(props.providerID);
  const groups = createMemo(() => {
    const q = live();
    if (!q) return [];
    let rawGroups = quotaGroupsForModel(q);
    if (q.groups?.length && props.modelIDs?.length) {
      const families = new Set(
        props.modelIDs.flatMap((mid) =>
          quotaGroupsForModel(q, mid).map((g) => ("family" in g ? g.family || "" : ""))
        )
      );
      if (families.size > 0) {
        rawGroups = q.groups.filter((g) => families.has(g.family || ""));
      }
    }
    return rawGroups
      .map((g) => ({
        family: "family" in g ? g.family : undefined,
        windows: localQuotaWindows(g, quotaNow()),
      }))
      .filter((g) => g.windows.length > 0);
  });
  const activeCooldownReset = createMemo(() =>
    resolveActiveCooldownReset(props.providerID)
  );

  return (
    <Show when={tool() || activeCooldownReset()}>
      <div
        data-provider-quota-bar={props.providerID}
        class="shrink-0 space-y-1 border-b border-[var(--border-subtle)] bg-[var(--bg-elevated)]/45 px-3 py-1.5"
      >
        <Show
          when={groups().length > 0}
          fallback={
            <Show when={tool()}>
              <div
                class="text-[11px] text-[var(--text-muted)]"
                title={t("models.cliQuotaRefreshHint")}
                aria-live="polite"
              >
                {t(loading() ? "models.cliQuotaLoading" : "models.cliQuotaUnknown")}
              </div>
            </Show>
          }
        >
          <For each={groups()}>
            {(group) => {
              const tightest = () => tightestWindow(group.windows);
              const reset = () => groupResetText(group.windows);
              const tip = () => groupSummaryTooltip(group);
              return (
                <div
                  class="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[11px] leading-snug tabular-nums"
                  title={tip()}
                  aria-label={tip()}
                >
                  <span class="inline-flex shrink-0 items-center gap-1.5 font-medium text-[var(--text-secondary)]">
                    <span
                      class={`h-1.5 w-1.5 shrink-0 rounded-full ${quotaBarClass(tightest()?.remainingPercent)}`}
                      aria-hidden="true"
                    />
                    {group.family ? familyLabel(group.family) : t("models.cliQuotaBarLabel")}
                  </span>
                  <span class="inline-flex items-center gap-1.5">
                    <For each={group.windows}>
                      {(w, idx) => (
                        <>
                          <Show when={idx() > 0}>
                            <span class="text-[var(--text-faint)]" aria-hidden="true">·</span>
                          </Show>
                          <span class={`whitespace-nowrap ${barWindowToneClass(w.remainingPercent)}`}>
                            {compactWindowText(w, true)}
                          </span>
                        </>
                      )}
                    </For>
                  </span>
                  <Show when={reset()}>
                    <span class="ml-auto whitespace-nowrap text-[10px] text-[var(--text-faint)]">
                      {reset()}
                    </span>
                  </Show>
                </div>
              );
            }}
          </For>
        </Show>

        <Show when={activeCooldownReset()}>
          <div class="inline-flex items-center gap-1 rounded bg-[var(--danger-surface)] px-1.5 py-px font-mono text-[10px] font-medium text-[var(--danger-text)]">
            {t("models.cliQuotaCooldownActive", { time: activeCooldownReset() })}
          </div>
        </Show>
      </div>
    </Show>
  );
}

const MAX_EXPANDED_QUOTA_CARDS = 64;
const expandedQuotaCards = new Set<string>();

function rememberQuotaCardExpanded(key: string, next: boolean) {
  if (!key) return;
  if (next) {
    expandedQuotaCards.delete(key);
    if (expandedQuotaCards.size >= MAX_EXPANDED_QUOTA_CARDS) {
      const oldest = expandedQuotaCards.values().next().value;
      if (oldest !== undefined) expandedQuotaCards.delete(oldest);
    }
    expandedQuotaCards.add(key);
  } else {
    expandedQuotaCards.delete(key);
  }
}

function tightestWindow(windows: LocalCLIQuotaWindow[]): LocalCLIQuotaWindow | undefined {
  return [...windows].sort((a, b) => a.remainingPercent! - b.remainingPercent!)[0];
}

function familyLabel(family: string): string {
  return t(family === "gemini" ? "models.cliQuotaGemini" : "models.cliQuotaThirdParty");
}

function groupSummaryTooltip(group: { family?: string; windows: LocalCLIQuotaWindow[] }): string {
  const lines = group.windows.map((w) => [windowText(w), resetText(w)].filter(Boolean).join(" · "));
  return group.family ? `${familyLabel(group.family)}\n${lines.join("\n")}` : lines.join("\n");
}

function groupSummaryLabel(group: { family?: string; windows: LocalCLIQuotaWindow[] }, w: LocalCLIQuotaWindow): string {
  const pct = formatCompactPercent(w.remainingPercent!);
  return group.family ? `${familyLabel(group.family)} ${pct}%` : compactWindowText(w);
}

export function LocalCliQuotaBadges(props: {
  quota?: LocalCLIQuotaSnapshot;
  providerID?: string;
  toolID?: string;
  modelID?: string;
  collapsible?: boolean;
  compact?: boolean;
}) {
  const activeCooldownReset = createMemo(() =>
    resolveActiveCooldownReset(props.providerID, props.modelID)
  );

  const tool = () => props.toolID
    ? (isQuotaTool(props.toolID) ? props.toolID : undefined)
    : localQuotaTool(props.providerID || "");
  const loading = () => !!tool() && isLocalQuotaLoading(tool()!);
  const live = () => localQuotaForProvider(props.providerID || "", props.toolID);
  const quota = () => live() ?? (tool() && !loading() && props.quota?.source === "history" ? props.quota : undefined);
  const groups = createMemo(() => quotaGroupsForModel(quota(), props.modelID)
    .map((g) => ({ family: "family" in g ? g.family : undefined, windows: localQuotaWindows(g, quotaNow()) }))
    .filter((g) => g.windows.length));
  const plan = () => live()?.planType ?? (!live() ? props.quota?.planType : undefined);
  const hasWeeklyUsage = () =>
    (props.quota?.weeklyTokens ?? 0) > 0 || (props.quota?.weeklyTurns ?? 0) > 0;
  const hasAny = () =>
    Boolean(tool() || activeCooldownReset()) ||
    (!props.compact && (Boolean(plan()) || hasWeeklyUsage()));
  const updatedHint = () => {
    if (!props.compact || !tool() || !groups().length) return undefined;
    const stamp = t(live() ? "models.cliQuotaUpdated" : "models.cliQuotaHistory", {
      time: formatSimpleDateTime(quota()?.updatedAt),
    });
    return plan() ? `${plan()} · ${stamp}` : stamp;
  };
  const showStatusLine = () =>
    Boolean(tool()) && (!props.compact || !live() || groups().length === 0);
  const expandKey = () => (props.toolID || props.providerID || "").trim();
  const [expanded, setExpandedSignal] = createSignal(
    Boolean(props.collapsible && expandedQuotaCards.has(expandKey()))
  );
  const canCollapse = () => Boolean(props.collapsible) && groups().length > 0;
  const isCollapsed = () => canCollapse() && !expanded();
  const toggleExpanded = () => {
    const next = !expanded();
    setExpandedSignal(next);
    rememberQuotaCardExpanded(expandKey(), next);
  };

  return (
    <Show when={hasAny()}>
      <div
        title={updatedHint()}
        class={
          props.compact
            ? "space-y-2 border-t border-[var(--border-subtle)] pt-2 text-[11px] leading-snug"
            : `flex flex-wrap items-center gap-1.5 text-[11px] leading-snug ${
                canCollapse() ? "mt-0.5 border-t border-[var(--border-subtle)]/60 pt-1.5" : ""
              }`
        }
      >
        <Show
          when={!isCollapsed()}
          fallback={
            <>
              <Show when={plan()}>
                <span class="rounded border border-[var(--border-subtle)] bg-[var(--bg-inset)] px-1.5 py-[1px] font-mono text-[10px] font-semibold uppercase text-[var(--text-secondary)]">
                  {plan()}
                </span>
              </Show>

              <For each={groups()}>
                {(group) => {
                  const tightest = tightestWindow(group.windows);
                  return (
                    <Show when={tightest}>
                      {(w) => (
                        <span
                          class={`whitespace-nowrap rounded border px-1.5 py-[1px] text-[10px] tabular-nums ${quotaToneClass(w().remainingPercent)}`}
                          title={groupSummaryTooltip(group)}
                        >
                          {groupSummaryLabel(group, w())}
                        </span>
                      )}
                    </Show>
                  );
                }}
              </For>

              <Show when={activeCooldownReset()}>
                <span class="inline-flex items-center gap-1 rounded border border-[var(--danger-border)] bg-[var(--danger-surface)] px-1.5 py-[1px] font-mono text-[10px] font-medium text-[var(--danger-text)]">
                  {t("models.cliQuotaCooldownActive", { time: activeCooldownReset() })}
                </span>
              </Show>

              <button
                type="button"
                aria-expanded="false"
                onClick={toggleExpanded}
                class="ml-auto inline-flex shrink-0 items-center gap-0.5 rounded-md px-1.5 py-0.5 text-[10px] font-medium text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
              >
                {t("models.cliQuotaDetails")}
                <ChevronDown size={11} />
              </button>
            </>
          }
        >
          <Show when={!props.compact && plan()}>
            <span class="rounded border border-[var(--border-subtle)] bg-[var(--bg-inset)] px-1.5 py-[1px] font-mono text-[10px] font-semibold uppercase text-[var(--text-secondary)]">
              {plan()}
            </span>
          </Show>

          <Show when={showStatusLine()}>
            <span class="text-[10px] text-[var(--text-muted)]" aria-live="polite">
              {groups().length
                ? t(live() ? "models.cliQuotaUpdated" : "models.cliQuotaHistory", { time: formatSimpleDateTime(quota()?.updatedAt) })
                : t(loading() ? "models.cliQuotaLoading" : "models.cliQuotaUnavailable")}
            </span>
          </Show>

          <Show when={canCollapse()}>
            <button
              type="button"
              aria-expanded="true"
              onClick={toggleExpanded}
              class="ml-auto inline-flex shrink-0 items-center gap-0.5 rounded-md px-1.5 py-0.5 text-[10px] font-medium text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
            >
              {t("models.cliQuotaCollapse")}
              <ChevronDown size={11} class="rotate-180" />
            </button>
          </Show>

          <For each={groups()}>
            {(group) => (
              <div class="w-full space-y-2">
                <Show when={group.family && (!props.modelID || groups().length > 1)}>
                  <div class="text-[10.5px] font-medium text-[var(--text-muted)]">
                    {familyLabel(group.family!)}
                  </div>
                </Show>
                <For each={group.windows}>
                  {(w) => (
                    <div class="space-y-1 tabular-nums">
                      <div class="flex flex-wrap items-baseline justify-between gap-x-2">
                        <span class={`font-medium ${quotaTextToneClass(w.remainingPercent)}`}>
                          {windowText(w)}
                        </span>
                        <span class="text-[10px] text-[var(--text-faint)]">{resetText(w)}</span>
                      </div>
                      <div class="h-1 overflow-hidden rounded-full bg-[var(--bg-hover)]" aria-hidden="true">
                        <div
                          class={`h-full rounded-full transition-[width] duration-200 ${quotaBarClass(w.remainingPercent)}`}
                          style={{ width: `${w.remainingPercent}%` }}
                        />
                      </div>
                    </div>
                  )}
                </For>
              </div>
            )}
          </For>

          <Show when={activeCooldownReset()}>
            <span class="inline-flex items-center gap-1 rounded border border-[var(--danger-border)] bg-[var(--danger-surface)] px-1.5 py-[1px] font-mono text-[10px] font-medium text-[var(--danger-text)]">
              {t("models.cliQuotaCooldownActive", { time: activeCooldownReset() })}
            </span>
          </Show>

          <Show when={!props.compact && hasWeeklyUsage()}>
            <span class="font-mono text-[10px] text-[var(--text-muted)]">
              {(props.quota?.weeklyTokens ?? 0) > 0
                ? t("models.cliQuotaWeeklyUsage", {
                    tokens: formatCompactTokenCount(props.quota?.weeklyTokens),
                    turns: props.quota?.weeklyTurns ?? 0,
                  })
                : t("models.cliQuotaWeeklyTurnsOnly", {
                    turns: props.quota?.weeklyTurns ?? 0,
                  })}
            </span>
          </Show>
        </Show>
      </div>
    </Show>
  );
}
