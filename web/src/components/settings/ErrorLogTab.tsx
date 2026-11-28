import { createEffect, createMemo, For, onCleanup, Show } from "solid-js";
import { ChevronRight, Download, FolderOpen, LoaderCircle, RefreshCw, RotateCcw, X } from "lucide-solid";
import { locale, t } from "../../i18n";
import {
  clearDiagnosticsActionError,
  diagnostics,
  exportDiagnostics,
  openDiagnosticsDirectory,
  refreshDiagnostics,
  resetDiagnosticsFilters,
  setDiagnosticsFilter,
} from "../../store/workspace";
import type { DiagnosticKind, DiagnosticLevel } from "../../services/diagnostics";
import { HelpTip } from "./setting-controls";

const control = "rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2.5 py-1 text-[12px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] cursor-pointer";
const button = "inline-flex items-center justify-center gap-1.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2.5 py-1 text-[12px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] disabled:opacity-50 disabled:cursor-default cursor-pointer";

interface HiddenFilterPill {
  key: "sessionID" | "providerID" | "kind";
  label: string;
  value: string;
}

function formatKindLabel(kind: DiagnosticKind | string): string {
  if (kind === "request") return t("diagnostics.kindRequest");
  if (kind === "system") return t("diagnostics.kindSystem");
  return kind;
}

export default function ErrorLogTab() {
  createEffect(() => {
    JSON.stringify(diagnostics.filters);
    const timer = setTimeout(() => void refreshDiagnostics(), 250);
    onCleanup(() => clearTimeout(timer));
  });

  const rows = () => diagnostics.entries.filter((entry) => entry.level === "ERROR" || entry.level === "WARN");

  const hiddenFilterPills = createMemo<HiddenFilterPill[]>(() => {
    const pills: HiddenFilterPill[] = [];
    if (diagnostics.filters.sessionID.trim()) {
      pills.push({
        key: "sessionID",
        label: t("diagnostics.session"),
        value: diagnostics.filters.sessionID.trim(),
      });
    }
    if (diagnostics.filters.providerID.trim()) {
      pills.push({
        key: "providerID",
        label: t("diagnostics.provider"),
        value: diagnostics.filters.providerID.trim(),
      });
    }
    if (diagnostics.filters.kind) {
      pills.push({
        key: "kind",
        label: t("diagnostics.kind"),
        value: formatKindLabel(diagnostics.filters.kind),
      });
    }
    return pills;
  });

  const hasAnyFilter = createMemo(() =>
    Boolean(
      hiddenFilterPills().length > 0 ||
        diagnostics.filters.level ||
        diagnostics.filters.q.trim()
    )
  );

  return (
    <div class="space-y-3 select-text">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <div class="flex min-w-0 items-center gap-2">
          <h3 class="text-[15px] font-semibold text-[var(--text-primary)]">{t("diagnostics.errorLogTitle")}</h3>
          <HelpTip text={t("diagnostics.errorLogSubtitle")} />
        </div>
        <div class="flex flex-wrap items-center gap-1.5">
          <button
            type="button"
            class={button}
            disabled={diagnostics.exporting}
            onClick={() => void exportDiagnostics()}
          >
            <Show when={!diagnostics.exporting} fallback={<LoaderCircle size={13} class="animate-spin" />}>
              <Download size={13} />
            </Show>
            <span>{diagnostics.exporting ? t("diagnostics.exporting") : t("diagnostics.export")}</span>
          </button>
          <button
            type="button"
            class={button}
            disabled={diagnostics.opening}
            title={diagnostics.directory || t("diagnostics.openDirectory")}
            onClick={() => void openDiagnosticsDirectory()}
          >
            <Show when={!diagnostics.opening} fallback={<LoaderCircle size={13} class="animate-spin" />}>
              <FolderOpen size={13} />
            </Show>
            <span>{diagnostics.opening ? t("diagnostics.openingDirectory") : t("diagnostics.openDirectory")}</span>
          </button>
          <button type="button" class={button} disabled={diagnostics.loading} title={t("diagnostics.refresh")} aria-label={t("diagnostics.refresh")} onClick={() => void refreshDiagnostics()}>
            <RefreshCw size={13} class={diagnostics.loading ? "animate-spin" : ""} />
          </button>
        </div>
      </div>

      <div class="flex flex-wrap items-center gap-1.5">
        <select aria-label={t("diagnostics.level")} class={control} value={diagnostics.filters.level} onChange={(e) => setDiagnosticsFilter("level", e.currentTarget.value as DiagnosticLevel | "")}>
          <option value="">{t("diagnostics.allLevels")}</option>
          <option value="ERROR">{t("diagnostics.error")}</option>
          <option value="WARN">{t("diagnostics.warn")}</option>
        </select>
        <input type="search" aria-label={t("diagnostics.search")} class={`${control} min-w-40 flex-1`} placeholder={t("diagnostics.searchPlaceholder")} value={diagnostics.filters.q} onInput={(e) => setDiagnosticsFilter("q", e.currentTarget.value)} />
        <Show when={hiddenFilterPills().length === 0 && hasAnyFilter()}>
          <button
            type="button"
            class={button}
            onClick={() => resetDiagnosticsFilters()}
          >
            <RotateCcw size={12} />
            <span>{t("diagnostics.resetFilters")}</span>
          </button>
        </Show>
      </div>

      <Show when={hiddenFilterPills().length > 0}>
        <div class="flex flex-wrap items-center gap-1.5">
          <For each={hiddenFilterPills()}>
            {(pill) => (
              <span class="inline-flex max-w-full items-center gap-1.5 rounded-full border border-[var(--accent-border)]/70 bg-[var(--accent-surface)]/55 px-2.5 py-0.5 text-[11.5px] text-[var(--text-primary)]">
                <span class="shrink-0 text-[var(--text-muted)]">{pill.label}:</span>
                <span class="truncate font-mono text-[11px] max-w-[220px]" title={pill.value}>{pill.value}</span>
                <button
                  type="button"
                  aria-label={t("diagnostics.removeFilter", { label: pill.label })}
                  onClick={() => setDiagnosticsFilter(pill.key, "")}
                  class="inline-flex h-4 w-4 shrink-0 items-center justify-center rounded-full text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] cursor-pointer"
                >
                  <X size={11} />
                </button>
              </span>
            )}
          </For>
          <button
            type="button"
            class="inline-flex items-center gap-1 rounded-full border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2.5 py-0.5 text-[11.5px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] cursor-pointer"
            onClick={() => resetDiagnosticsFilters()}
          >
            <RotateCcw size={11} />
            <span>{t("diagnostics.resetFilters")}</span>
          </button>
        </div>
      </Show>

      <Show when={diagnostics.actionError}>
        <div role="alert" class="flex items-start justify-between gap-2 rounded-xl border border-[var(--danger-border)] bg-[var(--danger-surface)] p-3 text-[12px] text-[var(--danger-text)]">
          <span class="min-w-0 break-words">{t("diagnostics.actionFailed", { error: diagnostics.actionError })}</span>
          <button
            type="button"
            aria-label={t("diagnostics.closeDetail")}
            onClick={() => clearDiagnosticsActionError()}
            class="shrink-0 rounded p-0.5 text-[var(--danger-text)]/80 hover:bg-black/10 hover:text-[var(--danger-text)] cursor-pointer"
          >
            <X size={13} />
          </button>
        </div>
      </Show>

      <Show when={diagnostics.error}>
        <p role="alert" class="rounded-xl border border-[var(--danger-border)] bg-[var(--danger-surface)] p-3 text-[12px] text-[var(--danger-text)]">{t("diagnostics.loadFailed", { error: diagnostics.error })}</p>
      </Show>
      <Show when={diagnostics.loaded && !diagnostics.loading && rows().length === 0}>
        <p role="status" class="rounded-xl border border-dashed border-[var(--border-subtle)] p-6 text-center text-[12px] text-[var(--text-muted)]">{t("diagnostics.errorLogEmpty")}</p>
      </Show>

      <div class="space-y-2">
        <For each={rows()}>
          {(entry) => (
            <details class="rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-inset)]/35 text-[12px]">
              <summary class="flex cursor-pointer list-none flex-wrap items-center gap-2 p-3 [&::-webkit-details-marker]:hidden">
                <span class={`rounded px-1.5 py-0.5 text-[11px] font-semibold ${entry.level === "ERROR" ? "bg-[var(--danger-surface)] text-[var(--danger-text)]" : "bg-[var(--warn-surface)] text-[var(--warn-text)]"}`}>
                  {entry.level === "ERROR" ? t("diagnostics.error") : t("diagnostics.warn")}
                </span>
                <time class="font-mono text-[11px] text-[var(--text-muted)]" dateTime={entry.time}>{new Date(entry.time).toLocaleString(locale())}</time>
                <span class="font-mono text-[11px] text-[var(--text-muted)]">{entry.source}</span>
                <span class="min-w-0 flex-1 truncate text-[var(--text-primary)]">{entry.message}</span>
                <ChevronRight size={13} class="text-[var(--text-faint)]" />
              </summary>
              <dl class="grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-1.5 border-t border-[var(--border-subtle)] p-3 text-[12px]">
                <dt class="text-[var(--text-muted)]">{t("diagnostics.message")}</dt>
                <dd class="whitespace-pre-wrap break-words font-mono text-[var(--text-primary)]">{entry.message}</dd>
                <Show when={entry.providerID}><dt class="text-[var(--text-muted)]">{t("diagnostics.provider")}</dt><dd class="text-[var(--text-secondary)]">{entry.providerID}</dd></Show>
                <Show when={entry.modelID}><dt class="text-[var(--text-muted)]">{t("diagnostics.colModel")}</dt><dd class="font-mono text-[var(--text-secondary)]">{entry.modelID}</dd></Show>
                <Show when={entry.sessionID}><dt class="text-[var(--text-muted)]">{t("diagnostics.session")}</dt><dd class="break-all font-mono text-[var(--text-secondary)]">{entry.sessionID}</dd></Show>
                <Show when={entry.status !== undefined}><dt class="text-[var(--text-muted)]">{t("diagnostics.colStatus")}</dt><dd class="font-mono text-[var(--text-secondary)]">{entry.status}</dd></Show>
              </dl>
            </details>
          )}
        </For>
      </div>
    </div>
  );
}
