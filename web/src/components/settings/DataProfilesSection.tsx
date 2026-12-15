// web/src/components/settings/DataProfilesSection.tsx
import { createMemo, createSignal, For, onCleanup, onMount, Show } from "solid-js";
import {
  CheckCircle2,
  Database,
  Download,
  Globe,
  KeyRound,
  Lock,
  Pencil,
  Plus,
  ShieldAlert,
  Square,
  Terminal,
  Trash2,
} from "lucide-solid";
import { t } from "../../i18n";
import {
  dataProfiles,
  errorMessageOf,
  isGoPanelDataProfile,
  loadDataProfiles,
  loadSSHForwards,
  removeDataProfile,
  runDataProfileTest,
  sshForwards,
  stopSSHForward,
  type DataProfileItem,
} from "../../store/workspace";
import {
  categoryForProfile,
  DataProfileForm,
  type DataProfileCategory,
} from "./DataProfileForm";
import { DataProfileSSHImportPanel } from "./DataProfileSSHImportPanel";
import { SegmentedPills, SettingGroup } from "./setting-controls";

export function DataProfilesSection() {
  const [category, setCategory] = createSignal<DataProfileCategory>("ssh");
  const [showForm, setShowForm] = createSignal(false);
  const [showSSHImport, setShowSSHImport] = createSignal(false);
  const [editingItem, setEditingItem] = createSignal<DataProfileItem | null>(null);

  const [testingId, setTestingId] = createSignal<string | null>(null);
  const [status, setStatus] = createSignal<{ ok: boolean; text: string } | null>(null);
  let statusTimer: ReturnType<typeof setTimeout> | undefined;

  const setTimedStatus = (next: { ok: boolean; text: string }) => {
    if (statusTimer !== undefined) clearTimeout(statusTimer);
    setStatus(next);
    if (next.ok) {
      statusTimer = setTimeout(() => {
        statusTimer = undefined;
        setStatus(null);
      }, 3000);
    }
  };
  onCleanup(() => {
    if (statusTimer !== undefined) clearTimeout(statusTimer);
  });

  onMount(() => {
    void loadDataProfiles().catch(() => {});
    void loadSSHForwards().catch(() => {});
  });

  const categoryCounts = createMemo(() => {
    const counts = { ssh: 0, database: 0, api: 0 };
    for (const item of dataProfiles()) {
      counts[categoryForProfile(item)] += 1;
    }
    return counts;
  });

  const formatCategoryLabel = (label: string, count: number) =>
    count > 0 ? `${label} (${count})` : label;

  const visibleProfiles = createMemo(() => {
    const active = category();
    return dataProfiles().filter((item) => categoryForProfile(item) === active);
  });

  const selectCategory = (next: DataProfileCategory) => {
    if (next === category()) return;
    setCategory(next);
    setShowForm(false);
    setShowSSHImport(false);
    setEditingItem(null);
    setStatus(null);
  };

  const toggleAddForm = () => {
    setShowSSHImport(false);
    if (showForm()) {
      setShowForm(false);
      setEditingItem(null);
    } else {
      setEditingItem(null);
      setShowForm(true);
    }
  };

  const toggleSSHImport = () => {
    if (showSSHImport()) {
      setShowSSHImport(false);
    } else {
      setShowForm(false);
      setEditingItem(null);
      setShowSSHImport(true);
    }
  };

  const startEdit = (item: DataProfileItem) => {
    setCategory(categoryForProfile(item));
    setShowSSHImport(false);
    setEditingItem(item);
    setStatus(null);
    setShowForm(true);
  };

  const onTest = async (profileId: string) => {
    if (testingId()) return;
    setTestingId(profileId);
    setStatus(null);
    try {
      await runDataProfileTest(profileId);
      setTimedStatus({ ok: true, text: t("settings.dataProfileTestOk", { id: profileId }) });
    } catch (err: unknown) {
      setTimedStatus({ ok: false, text: errorMessageOf(err, t("common.error")) });
    } finally {
      setTestingId(null);
    }
  };

  const onDelete = async (profileId: string) => {
    setStatus(null);
    try {
      await removeDataProfile(profileId);
      if (editingItem()?.id === profileId) {
        setEditingItem(null);
        setShowForm(false);
      }
      void loadSSHForwards().catch(() => {});
      setTimedStatus({ ok: true, text: t("settings.dataProfileDeleted", { id: profileId }) });
    } catch (err: unknown) {
      setTimedStatus({ ok: false, text: errorMessageOf(err, t("common.error")) });
    }
  };

  const onStopForward = async (forwardId: string) => {
    setStatus(null);
    try {
      await stopSSHForward(forwardId);
      setTimedStatus({ ok: true, text: t("settings.dataProfileForwardStopped", { id: forwardId }) });
    } catch (err: unknown) {
      setTimedStatus({ ok: false, text: errorMessageOf(err, t("common.error")) });
    }
  };

  const activeTitle = () => {
    const c = category();
    if (c === "ssh") return t("settings.connectionsTabSsh");
    if (c === "database") return t("settings.connectionsTabDatabase");
    return t("settings.connectionsTabApi");
  };

  const activeTip = () => {
    const c = category();
    if (c === "ssh") return t("settings.connectionsSshTip");
    if (c === "database") return t("settings.connectionsDatabaseTip");
    return t("settings.connectionsApiTip");
  };

  const activeEmptyText = () => {
    const c = category();
    if (c === "ssh") return t("settings.connectionsSshEmpty");
    if (c === "database") return t("settings.connectionsDatabaseEmpty");
    return t("settings.connectionsApiEmpty");
  };

  return (
    <div class="space-y-5">
      <div class="space-y-2.5">
        <SegmentedPills<DataProfileCategory>
          value={category()}
          onChange={selectCategory}
          options={[
            {
              id: "ssh",
              label: () => formatCategoryLabel(t("settings.connectionsTabSsh"), categoryCounts().ssh),
              icon: Terminal,
            },
            {
              id: "database",
              label: () => formatCategoryLabel(t("settings.connectionsTabDatabase"), categoryCounts().database),
              icon: Database,
            },
            {
              id: "api",
              label: () => formatCategoryLabel(t("settings.connectionsTabApi"), categoryCounts().api),
              icon: Globe,
            },
          ]}
        />
        <p class="flex items-center gap-1.5 px-1 text-[12px] text-[var(--text-muted)]">
          <Lock size={12} class="shrink-0 text-[var(--accent-primary)]" />
          <span>{t("settings.connectionsUsageHint")}</span>
        </p>
      </div>

      <SettingGroup
        title={activeTitle()}
        tip={activeTip()}
        action={
          <div class="flex items-center gap-1.5">
            <Show when={category() === "ssh"}>
              <button
                type="button"
                onClick={toggleSSHImport}
                class="hoxi-press inline-flex items-center gap-1 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2.5 py-1 text-[12px] font-medium text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
              >
                <Download size={12} />
                <span>{t("settings.dataProfileSshImportBtn")}</span>
              </button>
            </Show>
            <button
              type="button"
              onClick={toggleAddForm}
              class="hoxi-press inline-flex items-center gap-1 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2.5 py-1 text-[12px] font-medium text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
            >
              <Show when={!showForm()}>
                <Plus size={12} />
              </Show>
              <span>{showForm() ? t("common.cancel") : t("models.add")}</span>
            </button>
          </div>
        }
      >
        <Show when={category() === "ssh" && showSSHImport()}>
          <DataProfileSSHImportPanel
            onClose={() => setShowSSHImport(false)}
            onImported={(count) =>
              setTimedStatus({ ok: true, text: t("settings.dataProfileSshImported", { count }) })
            }
            onError={(text) => setTimedStatus({ ok: false, text })}
          />
        </Show>

        <Show when={showForm()}>
          <DataProfileForm
            category={category()}
            editingItem={editingItem()}
            onSaved={(savedId, testedOk) => {
              setEditingItem(null);
              setShowForm(false);
              setTimedStatus({
                ok: true,
                text: testedOk
                  ? t("settings.dataProfileTestOk", { id: savedId })
                  : t("settings.dataProfileSaved", { id: savedId }),
              });
            }}
            onSavedTestFailed={(saved, errorText) => {
              setEditingItem(saved);
              setTimedStatus({ ok: false, text: errorText });
            }}
            onCancel={() => {
              setEditingItem(null);
              setShowForm(false);
            }}
            onError={(text) => setTimedStatus({ ok: false, text })}
          />
        </Show>

        <Show
          when={visibleProfiles().length > 0}
          fallback={
            <Show when={!showForm() && !(category() === "ssh" && showSSHImport())}>
              <div class="px-5 py-4 space-y-3">
                <p class="text-[12.5px] text-[var(--text-muted)]">
                  {activeEmptyText()}
                </p>
                <div class="flex flex-wrap items-center gap-2">
                  <Show when={category() === "ssh"}>
                    <button
                      type="button"
                      onClick={toggleSSHImport}
                      class="hoxi-press inline-flex items-center gap-1.5 rounded-xl bg-[var(--accent-primary)] px-3 py-1.5 text-[12px] font-medium text-[var(--accent-foreground)] cursor-pointer"
                    >
                      <Download size={12} />
                      <span>{t("settings.dataProfileSshImportBtn")}</span>
                    </button>
                  </Show>
                  <button
                    type="button"
                    onClick={toggleAddForm}
                    class="hoxi-press inline-flex items-center gap-1 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-3 py-1.5 text-[12px] font-medium text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
                  >
                    <Plus size={12} />
                    <span>{t("models.add")}</span>
                  </button>
                </div>
              </div>
            </Show>
          }
        >
          <div class="p-4 space-y-1.5">
            <For each={visibleProfiles()}>
              {(item) => (
                <div class="flex items-center justify-between gap-2 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)]/70 px-3.5 py-2">
                  <div class="flex items-center gap-2 min-w-0">
                    <Show
                      when={item.kind === "ssh"}
                      fallback={
                        <Show
                          when={item.kind === "http_api"}
                          fallback={<Database size={14} class="text-[var(--accent-primary)] shrink-0" />}
                        >
                          <Globe size={14} class="text-[var(--accent-primary)] shrink-0" />
                        </Show>
                      }
                    >
                      <Terminal size={14} class="text-[var(--accent-primary)] shrink-0" />
                    </Show>
                    <span class="font-mono text-[12px] font-semibold text-[var(--text-primary)] shrink-0">
                      {item.id}
                    </span>
                    <Show when={item.kind !== "ssh"}>
                      <span class="rounded-md bg-[var(--bg-inset)] px-1.5 py-0.5 font-mono text-[10px] uppercase text-[var(--text-secondary)] shrink-0">
                        {isGoPanelDataProfile(item) ? "gopanel" : item.kind}
                      </span>
                    </Show>
                    <Show when={item.readOnly}>
                      <span class="rounded-md bg-[var(--ok-surface)] px-1.5 py-0.5 text-[10px] font-medium text-[var(--ok-text)] shrink-0">
                        RO
                      </span>
                    </Show>
                    <Show when={item.kind === "ssh" && item.tier === "production"}>
                      <span class="inline-flex items-center gap-0.5 rounded-md bg-[var(--danger-surface)] px-1.5 py-0.5 text-[10px] font-semibold text-[var(--danger-text)] shrink-0">
                        <ShieldAlert size={10} />
                        <span>{t("settings.dataProfileProdBadge")}</span>
                      </span>
                    </Show>
                    <Show when={item.hasAuth}>
                      <span class="inline-flex items-center gap-0.5 rounded-md bg-[var(--bg-inset)] px-1.5 py-0.5 text-[10px] font-medium text-[var(--accent-primary)] shrink-0">
                        <KeyRound size={10} />
                        <span>{item.keyHint || t("settings.dataProfileAuthBadge")}</span>
                      </span>
                    </Show>
                    <Show when={item.kind === "ssh" && item.hasCertificate}>
                      <span
                        title={item.certificateHint || "OpenSSH Certificate"}
                        class="rounded-md bg-[var(--bg-inset)] px-1.5 py-0.5 font-mono text-[10px] font-medium text-[var(--ok-text)] shrink-0"
                      >
                        CERT
                      </span>
                    </Show>
                    <Show when={item.targetHint}>
                      <span
                        title={item.description || item.targetHint}
                        class="truncate font-mono text-[11px] text-[var(--text-muted)]"
                      >
                        {item.targetHint}
                      </span>
                    </Show>
                  </div>
                  <div class="flex items-center gap-1.5 shrink-0">
                    <button
                      type="button"
                      onClick={() => startEdit(item)}
                      title={t("settings.dataProfileEditBtn")}
                      aria-label={t("settings.dataProfileEditBtn")}
                      class="inline-flex items-center gap-1 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2 py-1 text-[11px] text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer"
                    >
                      <Pencil size={12} />
                      <span>{t("settings.dataProfileEditBtn")}</span>
                    </button>
                    <button
                      type="button"
                      disabled={testingId() === item.id}
                      onClick={() => void onTest(item.id)}
                      class="inline-flex items-center gap-1 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2.5 py-1 text-[11px] text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer"
                    >
                      <CheckCircle2 size={12} />
                      {testingId() === item.id ? t("settings.dataProfileTestingBtn") : t("settings.dataProfileTestBtn")}
                    </button>
                    <button
                      type="button"
                      onClick={() => void onDelete(item.id)}
                      title={t("common.delete")}
                      aria-label={t("common.delete")}
                      class="text-[var(--text-muted)] hover:text-[var(--danger-text)] p-1 cursor-pointer"
                    >
                      <Trash2 size={13} />
                    </button>
                  </div>
                </div>
              )}
            </For>
          </div>
        </Show>

        <Show when={status()}>
          <div class="px-4 py-2.5">
            <div
              class={`rounded-xl border px-3.5 py-2 text-[12px] ${
                status()!.ok
                  ? "border-[var(--ok-border)] bg-[var(--ok-surface)] text-[var(--ok-text)]"
                  : "border-[var(--danger-border)] bg-[var(--danger-surface)] text-[var(--danger-text)]"
              }`}
            >
              {status()!.text}
            </div>
          </div>
        </Show>
      </SettingGroup>

      <Show when={category() === "ssh" && sshForwards().length > 0}>
        <SettingGroup title={t("settings.dataProfileForwardsTitle")}>
          <div class="p-4 space-y-1.5">
            <For each={sshForwards()}>
              {(fwd) => (
                <div class="flex items-center justify-between gap-2 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)]/70 px-3.5 py-2 text-[11.5px]">
                  <div class="flex items-center gap-2 min-w-0 font-mono">
                    <span class="font-semibold text-[var(--text-primary)] shrink-0">{fwd.profileID}</span>
                    <span class="truncate text-[var(--accent-primary)]">{fwd.previewUrl}</span>
                    <span class="text-[var(--text-muted)] shrink-0">
                      → {fwd.remoteHost}:{fwd.remotePort}
                    </span>
                  </div>
                  <button
                    type="button"
                    onClick={() => void onStopForward(fwd.id)}
                    class="inline-flex items-center gap-1 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2 py-0.5 text-[11px] text-[var(--danger-text)] hover:bg-[var(--danger-surface)] cursor-pointer shrink-0"
                  >
                    <Square size={10} />
                    <span>{t("settings.dataProfileForwardsStopBtn")}</span>
                  </button>
                </div>
              )}
            </For>
          </div>
        </SettingGroup>
      </Show>
    </div>
  );
}
