// web/src/components/settings/DataProfileSSHImportPanel.tsx
import { createMemo, createSignal, For, onCleanup, onMount, Show } from "solid-js";
import { Download, Lock, RefreshCw, Terminal, X } from "lucide-solid";
import { t } from "../../i18n";
import {
  buildSSHConfigImportPayload,
  dataProfiles,
  errorMessageOf,
  loadSSHConfigHosts,
  parseDataProfileTargetHint,
  upsertDataProfile,
  type SSHConfigHostItem,
} from "../../store/workspace";

export interface DataProfileSSHImportPanelProps {
  onClose: () => void;
  onImported: (count: number) => void;
  onError: (message: string) => void;
}

export function DataProfileSSHImportPanel(props: DataProfileSSHImportPanelProps) {
  const [hosts, setHosts] = createSignal<SSHConfigHostItem[]>([]);
  const [loading, setLoading] = createSignal(false);
  const [importing, setImporting] = createSignal(false);
  const [selected, setSelected] = createSignal<string[]>([]);

  const importedAliases = createMemo(() => {
    const existing = new Set<string>();
    for (const item of dataProfiles()) {
      if (item.kind !== "ssh") continue;
      existing.add(item.id);
      const parsed = parseDataProfileTargetHint(item);
      if (parsed.host) existing.add(parsed.host);
    }
    return existing;
  });

  const selectableHosts = createMemo(() =>
    hosts().filter((item) => !importedAliases().has(item.alias)),
  );

  const effectiveSelected = createMemo(() => {
    const allowed = new Set(selectableHosts().map((h) => h.alias));
    return selected().filter((alias) => allowed.has(alias));
  });

  let disposed = false;
  let refreshSeq = 0;

  onCleanup(() => {
    disposed = true;
  });

  const refreshHosts = async () => {
    const seq = ++refreshSeq;
    setLoading(true);
    try {
      const list = await loadSSHConfigHosts();
      if (disposed || seq !== refreshSeq) return;
      setHosts(list);
      const existing = importedAliases();
      setSelected(list.filter((h) => !existing.has(h.alias)).map((h) => h.alias));
    } catch (err: unknown) {
      if (disposed || seq !== refreshSeq) return;
      props.onError(errorMessageOf(err, t("common.error")));
    } finally {
      if (!disposed && seq === refreshSeq) setLoading(false);
    }
  };

  onMount(() => {
    void refreshHosts();
  });

  const isSelected = (alias: string) => effectiveSelected().includes(alias);

  const toggleAlias = (alias: string) => {
    setSelected((prev) =>
      prev.includes(alias) ? prev.filter((a) => a !== alias) : [...prev, alias],
    );
  };

  const toggleSelectAll = () => {
    const candidates = selectableHosts().map((h) => h.alias);
    if (effectiveSelected().length === candidates.length) {
      setSelected([]);
    } else {
      setSelected(candidates);
    }
  };

  const onImport = async () => {
    const chosen = new Set(effectiveSelected());
    const targets = hosts().filter((h) => chosen.has(h.alias) && !importedAliases().has(h.alias));
    if (targets.length === 0 || importing()) return;
    setImporting(true);
    let count = 0;
    try {
      const existingIds = new Set(dataProfiles().map((item) => item.id));
      for (const host of targets) {
        const payload = buildSSHConfigImportPayload(host, existingIds);
        existingIds.add(payload.id);
        await upsertDataProfile(payload);
        count++;
        setSelected((prev) => prev.filter((a) => a !== host.alias));
      }
      props.onImported(count);
      props.onClose();
    } catch (err: unknown) {
      if (count > 0) props.onImported(count);
      props.onError(errorMessageOf(err, t("common.error")));
    } finally {
      if (!disposed) setImporting(false);
    }
  };

  return (
    <div class="border-b border-[var(--border-subtle)] bg-[var(--bg-inset)]/40 p-4 space-y-2.5">
      <div class="flex items-center justify-between gap-2">
        <div class="min-w-0">
          <div class="flex items-center gap-1.5 text-[12.5px] font-medium text-[var(--text-primary)]">
            <Terminal size={13} class="text-[var(--accent-primary)] shrink-0" />
            <span>{t("settings.dataProfileSshImportTitle")}</span>
          </div>
          <p class="mt-0.5 text-[11.5px] text-[var(--text-muted)]">
            {t("settings.dataProfileSshImportSubtitle")}
          </p>
        </div>
        <div class="flex items-center gap-1.5 shrink-0">
          <button
            type="button"
            disabled={loading()}
            onClick={() => void refreshHosts()}
            title={t("settings.dataProfileSshImportRefresh")}
            class="inline-flex items-center gap-1 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2 py-1 text-[11px] text-[var(--text-secondary)] hover:text-[var(--text-primary)] disabled:opacity-50 cursor-pointer"
          >
            <RefreshCw size={11} class={loading() ? "animate-spin" : ""} />
            <span>{t("settings.dataProfileSshImportRefresh")}</span>
          </button>
          <button
            type="button"
            onClick={() => props.onClose()}
            title={t("common.cancel")}
            class="rounded-lg p-1 text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
          >
            <X size={13} />
          </button>
        </div>
      </div>

      <Show
        when={!loading()}
        fallback={
          <p class="py-2 text-[12px] text-[var(--text-muted)]">
            {t("settings.dataProfileSshImportLoading")}
          </p>
        }
      >
        <Show
          when={hosts().length > 0}
          fallback={
            <p class="py-2 text-[12px] text-[var(--text-muted)]">
              {t("settings.dataProfileSshImportEmpty")}
            </p>
          }
        >
          <div class="max-h-52 overflow-y-auto space-y-1 pr-0.5">
            <For each={hosts()}>
              {(item) => {
                const already = () => importedAliases().has(item.alias);
                const hint = () => {
                  const parts: string[] = [];
                  if (item.username) parts.push(`${item.username}@`);
                  if (item.port) parts.push(`:${item.port}`);
                  return parts.join(" ");
                };
                return (
                  <label
                    class={`flex items-center justify-between gap-2 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)]/80 px-3 py-1.5 text-[12px] ${
                      already() ? "opacity-60 cursor-default" : "cursor-pointer hover:bg-[var(--bg-hover)]"
                    }`}
                  >
                    <span class="flex items-center gap-2 min-w-0">
                      <input
                        type="checkbox"
                        disabled={already() || importing()}
                        checked={!already() && isSelected(item.alias)}
                        onChange={() => toggleAlias(item.alias)}
                        class="accent-[var(--accent-primary)]"
                      />
                      <span class="truncate font-mono font-medium text-[var(--text-primary)]">
                        {item.alias}
                      </span>
                      <Show when={hint()}>
                        <span class="truncate font-mono text-[11px] text-[var(--text-muted)]">
                          {hint()}
                        </span>
                      </Show>
                    </span>
                    <span class="flex items-center gap-1.5 shrink-0">
                      <Show
                        when={!already()}
                        fallback={
                          <span class="rounded-md bg-[var(--bg-inset)] px-1.5 py-0.5 text-[10px] font-medium text-[var(--text-muted)]">
                            {t("settings.dataProfileSshImportAlreadyImported")}
                          </span>
                        }
                      >
                        <span class="inline-flex items-center gap-0.5 rounded-md bg-[var(--ok-surface)] px-1.5 py-0.5 text-[10px] font-medium text-[var(--ok-text)]">
                          <Lock size={9} />
                          <span>RO</span>
                        </span>
                      </Show>
                    </span>
                  </label>
                );
              }}
            </For>
          </div>

          <div class="flex flex-wrap items-center justify-between gap-2 pt-1">
            <Show when={selectableHosts().length > 0}>
              <button
                type="button"
                disabled={importing()}
                onClick={toggleSelectAll}
                class="text-[11.5px] font-medium text-[var(--accent-primary)] hover:underline disabled:opacity-50 cursor-pointer"
              >
                {effectiveSelected().length === selectableHosts().length
                  ? t("settings.dataProfileSshImportClearAll")
                  : t("settings.dataProfileSshImportSelectAll")}
              </button>
            </Show>
            <div class="ml-auto flex items-center gap-2">
              <button
                type="button"
                disabled={importing() || effectiveSelected().length === 0}
                onClick={() => void onImport()}
                class="inline-flex items-center gap-1 rounded-xl bg-[var(--accent-primary)] px-3 py-1.5 text-[12px] font-medium text-[var(--accent-foreground)] disabled:opacity-40 cursor-pointer"
              >
                <Download size={12} />
                <span>
                  {importing()
                    ? t("settings.dataProfileSshImportingBtn")
                    : t("settings.dataProfileSshImportSubmitBtn", { count: effectiveSelected().length })}
                </span>
              </button>
            </div>
          </div>
        </Show>
      </Show>
    </div>
  );
}
