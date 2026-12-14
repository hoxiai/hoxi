import { createEffect, createMemo, createSignal, For, Show } from "solid-js";
import { Archive, ArchiveRestore, Search } from "lucide-solid";
import { t } from "../../i18n";
import type { WorkspaceProfile } from "../../services/api";
import {
  archivedSavedWorkspaces,
  archiveWorkspaceProfile,
  closeWorkspaceModal,
  countRunningWorkspaceSessions,
  DEFAULT_WORKSPACE_IDENTITY_COLOR,
  enabledSchedulesForWorkspace,
  errorMessageOf,
  normalizeFolderPath,
  openCreateWorkspaceModal,
  openDeleteWorkspaceModal,
  openEditWorkspaceModal,
  removeWorkspaceProfile,
  requestArchiveWorkspace,
  restoreWorkspaceProfile,
  setWorkspaceManageTab,
  surfaceMode,
  switchWorkspace,
  workspace,
  workspaceDisplayName,
  workspacePrimaryFolder,
} from "../../store/workspace";
import { surfaceExtension } from "./surface-extension";
import { buildAllProjects, FolderIcon, shortenPath } from "./left-nav-helpers";

export function folderBaseName(p: string): string {
  const parts = normalizeFolderPath(p).split(/[\\/]/).filter(Boolean);
  return parts[parts.length - 1] || p;
}

function formatArchivedDate(raw?: string): string {
  if (!raw) return "";
  const ms = Date.parse(raw);
  if (!Number.isFinite(ms)) return "";
  try {
    return new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric" }).format(ms);
  } catch {
    return new Date(ms).toLocaleDateString();
  }
}

export function ArchiveWorkspaceModalView(props: {
  targetProfile?: WorkspaceProfile;
}) {
  const [saving, setSaving] = createSignal(false);
  const [pauseSchedules, setPauseSchedules] = createSignal(true);
  const [errorMsg, setErrorMsg] = createSignal<string | null>(null);

  const targetKey = () =>
    props.targetProfile?.id || workspace.editingWorkspaceDir || workspace.rootDir;
  const targetName = () =>
    props.targetProfile?.name ||
    workspaceDisplayName(workspace.editingWorkspaceDir || workspace.rootDir);
  const runningCount = createMemo(() => countRunningWorkspaceSessions(targetKey()));
  const enabledSchedules = createMemo(() => enabledSchedulesForWorkspace(targetKey()));

  createEffect(() => {
    void targetKey();
    setPauseSchedules(true);
    setErrorMsg(null);
  });

  const handleConfirmArchive = async () => {
    if (saving()) return;
    setSaving(true);
    setErrorMsg(null);
    try {
      const idOrDir = targetKey();
      if (idOrDir) {
        await archiveWorkspaceProfile(idOrDir, {
          pauseSchedules: enabledSchedules().length > 0 && pauseSchedules(),
        });
      }
      closeWorkspaceModal();
    } catch (err) {
      setErrorMsg(errorMessageOf(err, t("common.error")));
    } finally {
      setSaving(false);
    }
  };

  return (
    <div class="w-full max-w-[420px] rounded-xl border border-zinc-200 dark:border-zinc-800 bg-white dark:bg-[#16161A] hoxi-modal-panel hoxi-elevation-4 overflow-hidden">
      <div class="px-5 pt-4 pb-3 space-y-2.5">
        <div class="flex items-center gap-2">
          <Archive size={16} class="text-[var(--accent-primary)] shrink-0" />
          <h3 class="text-[15px] font-semibold text-zinc-900 dark:text-zinc-100">
            {t("leftNav.archiveWorkspaceTitle")}
          </h3>
        </div>
        <p class="text-[13px] text-zinc-600 dark:text-zinc-400 leading-relaxed">
          {t("leftNav.archiveWorkspaceDesc", { name: targetName() })}
        </p>

        <Show when={runningCount() > 0}>
          <div class="px-3 py-2 rounded-lg bg-amber-500/10 border border-amber-500/25 text-[12px] text-amber-700 dark:text-amber-300">
            {t("leftNav.archiveWorkspaceRunningWarn", { count: runningCount() })}
          </div>
        </Show>

        <Show when={enabledSchedules().length > 0}>
          <label class="flex items-start gap-2 rounded-lg border border-zinc-200/80 dark:border-zinc-800 bg-zinc-50/70 dark:bg-zinc-900/40 px-3 py-2 text-[12px] text-zinc-700 dark:text-zinc-300 cursor-pointer">
            <input
              type="checkbox"
              checked={pauseSchedules()}
              onChange={(e) => setPauseSchedules(e.currentTarget.checked)}
              class="mt-0.5 rounded border-zinc-300 dark:border-zinc-700 accent-[var(--accent-primary)]"
            />
            <span>
              {t("leftNav.archiveWorkspaceSchedulesWarn", { count: enabledSchedules().length })}
            </span>
          </label>
        </Show>

        <Show when={errorMsg()}>
          <div class="px-3 py-2 rounded-lg bg-rose-500/10 border border-rose-500/30 text-[12px] text-rose-500">
            {errorMsg()}
          </div>
        </Show>
      </div>
      <div class="flex items-center justify-end gap-2 px-5 py-3 border-t border-zinc-100 dark:border-zinc-800/80 bg-zinc-50/50 dark:bg-zinc-900/40">
        <button
          type="button"
          onClick={closeWorkspaceModal}
          disabled={saving()}
          class="px-3.5 py-1.5 rounded-lg text-[13px] font-medium text-zinc-600 dark:text-zinc-400 hover:bg-zinc-200/60 dark:hover:bg-zinc-800 transition-colors cursor-pointer"
        >
          {t("common.cancel")}
        </button>
        <button
          type="button"
          onClick={() => void handleConfirmArchive()}
          disabled={saving()}
          class="px-4 py-1.5 rounded-lg text-[13px] font-medium bg-[var(--accent-primary)] hover:opacity-90 text-[var(--accent-foreground)] disabled:opacity-40 transition-opacity shadow-sm cursor-pointer"
        >
          {t("leftNav.archiveWorkspaceConfirm")}
        </button>
      </div>
    </div>
  );
}

export function DeleteWorkspaceModalView(props: {
  targetProfile?: WorkspaceProfile;
}) {
  const [saving, setSaving] = createSignal(false);
  const [errorMsg, setErrorMsg] = createSignal<string | null>(null);

  const handleConfirmDelete = async () => {
    if (saving()) return;
    setSaving(true);
    setErrorMsg(null);
    try {
      const idOrDir =
        props.targetProfile?.id ||
        workspace.editingWorkspaceDir ||
        workspace.rootDir;
      if (idOrDir) {
        await removeWorkspaceProfile(idOrDir);
      }
      closeWorkspaceModal();
    } catch (err) {
      setErrorMsg(errorMessageOf(err, t("common.error")));
    } finally {
      setSaving(false);
    }
  };

  return (
    <div class="w-full max-w-[400px] rounded-xl border border-zinc-200 dark:border-zinc-800 bg-white dark:bg-[#16161A] hoxi-modal-panel hoxi-elevation-4 overflow-hidden">
      <div class="px-5 pt-4 pb-3">
        <h3 class="text-[15px] font-semibold text-zinc-900 dark:text-zinc-100">
          {t("leftNav.deleteWorkspaceTitle")}
        </h3>
        <p class="mt-1.5 text-[13px] text-zinc-600 dark:text-zinc-400 leading-relaxed">
          {t("leftNav.deleteWorkspaceDesc", {
            name:
              props.targetProfile?.name ||
              workspaceDisplayName(
                workspace.editingWorkspaceDir || workspace.rootDir
              ),
          })}
        </p>
        <Show when={errorMsg()}>
          <div class="mt-2 px-3 py-2 rounded-lg bg-rose-500/10 border border-rose-500/30 text-[12px] text-rose-500">
            {errorMsg()}
          </div>
        </Show>
      </div>
      <div class="flex items-center justify-end gap-2 px-5 py-3 border-t border-zinc-100 dark:border-zinc-800/80 bg-zinc-50/50 dark:bg-zinc-900/40">
        <button
          type="button"
          onClick={closeWorkspaceModal}
          disabled={saving()}
          class="px-3.5 py-1.5 rounded-lg text-[13px] font-medium text-zinc-600 dark:text-zinc-400 hover:bg-zinc-200/60 dark:hover:bg-zinc-800 transition-colors"
        >
          {t("common.cancel")}
        </button>
        <button
          type="button"
          onClick={() => void handleConfirmDelete()}
          disabled={saving()}
          class="px-4 py-1.5 rounded-lg text-[13px] font-medium bg-rose-600 hover:bg-rose-500 text-white disabled:opacity-40 transition-colors shadow-sm"
        >
          {t("leftNav.deleteWorkspace")}
        </button>
      </div>
    </div>
  );
}

export function ManageWorkspacesModalView() {
  const [filterQuery, setFilterQuery] = createSignal("");
  const [busyKey, setBusyKey] = createSignal<string | null>(null);
  const [errorMsg, setErrorMsg] = createSignal<string | null>(null);
  const activeTab = () => workspace.workspaceManageTab;

  const allManagedWorkspaces = createMemo(() => {
    const mode = surfaceMode();
    return buildAllProjects(mode)
      .filter((entry) =>
        mode !== "work" || !surfaceExtension.isWorkspaceVisible
          ? true
          : surfaceExtension.isWorkspaceVisible(entry.path)
      )
      .map((entry) => ({
        key: entry.workspaceId || entry.path,
        id: entry.workspaceId,
        name: entry.name,
        color: entry.color || DEFAULT_WORKSPACE_IDENTITY_COLOR,
        primaryDir: entry.path,
        folders: entry.folders,
      }));
  });

  const allArchivedWorkspaces = createMemo(() => {
    const mode = surfaceMode();
    return archivedSavedWorkspaces(mode)
      .map((prof) => {
        const primaryDir = normalizeFolderPath(workspacePrimaryFolder(prof));
        return {
          key: prof.id || primaryDir,
          id: prof.id,
          name: prof.name || folderBaseName(primaryDir),
          color: prof.color || DEFAULT_WORKSPACE_IDENTITY_COLOR,
          primaryDir,
          folders: prof.folders || [],
          archivedAt: prof.archivedAt || prof.updatedAt,
        };
      })
      .filter((item) =>
        mode !== "work" || !surfaceExtension.isWorkspaceVisible
          ? true
          : surfaceExtension.isWorkspaceVisible(item.primaryDir)
      );
  });

  const matchesFilter = (item: {
    name: string;
    primaryDir: string;
    folders: Array<{ path: string }>;
  }) => {
    const q = filterQuery().trim().toLowerCase();
    if (!q) return true;
    return (
      item.name.toLowerCase().includes(q) ||
      item.primaryDir.toLowerCase().includes(q) ||
      item.folders.some((f) => f.path.toLowerCase().includes(q))
    );
  };

  const filteredActive = createMemo(() => allManagedWorkspaces().filter(matchesFilter));
  const filteredArchived = createMemo(() => allArchivedWorkspaces().filter(matchesFilter));

  const handleArchiveRow = async (key: string, idOrDir: string) => {
    if (busyKey()) return;
    setBusyKey(key);
    setErrorMsg(null);
    try {
      await requestArchiveWorkspace(idOrDir);
    } catch (err) {
      setErrorMsg(errorMessageOf(err, t("common.error")));
    } finally {
      setBusyKey(null);
    }
  };

  const handleRestoreRow = async (key: string, idOrDir: string, switchTo = false) => {
    if (busyKey()) return;
    setBusyKey(key);
    setErrorMsg(null);
    try {
      await restoreWorkspaceProfile(idOrDir, { switchTo });
      if (switchTo) closeWorkspaceModal();
    } catch (err) {
      setErrorMsg(errorMessageOf(err, t("common.error")));
    } finally {
      setBusyKey(null);
    }
  };

  return (
    <div class="w-full max-w-[520px] rounded-xl border border-zinc-200 dark:border-zinc-800 bg-white dark:bg-[#16161A] hoxi-modal-panel hoxi-elevation-4 overflow-hidden">
      <div class="flex items-start justify-between px-5 pt-4 pb-3 border-b border-zinc-100 dark:border-zinc-800/80">
        <div>
          <h3 class="text-[15px] font-semibold text-zinc-900 dark:text-zinc-100">
            {t("leftNav.manageWorkspacesTitle")}
          </h3>
          <p class="mt-0.5 text-[12px] text-zinc-500 dark:text-zinc-400">
            {t("leftNav.manageWorkspacesDesc")}
          </p>
        </div>
        <button
          type="button"
          onClick={() => {
            if (surfaceMode() === "work") surfaceExtension.onCreateWorkspaceIntent?.();
            openCreateWorkspaceModal();
          }}
          class="inline-flex items-center gap-1 px-2.5 py-1 rounded-lg text-[12px] font-medium bg-[var(--accent-primary)] hover:opacity-90 text-[var(--accent-foreground)] transition-opacity cursor-pointer"
        >
          + {t("leftNav.newWorkspace")}
        </button>
      </div>

      {/* Tabs + Search */}
      <div class="px-4 pt-3 pb-1 flex flex-wrap items-center justify-between gap-2">
        <div class="inline-flex items-center rounded-lg bg-zinc-100/90 dark:bg-zinc-900 p-0.5 border border-zinc-200/70 dark:border-zinc-800">
          <button
            type="button"
            data-manage-workspaces-tab="active"
            onClick={() => {
              setErrorMsg(null);
              setWorkspaceManageTab("active");
            }}
            class={`inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md text-[12px] font-medium transition-colors cursor-pointer ${
              activeTab() === "active"
                ? "bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 shadow-xs"
                : "text-zinc-500 dark:text-zinc-400 hover:text-zinc-800 dark:hover:text-zinc-200"
            }`}
          >
            <span>{t("leftNav.activeWorkspacesTab")}</span>
            <span class="font-mono text-[11px] opacity-75">{allManagedWorkspaces().length}</span>
          </button>
          <button
            type="button"
            data-manage-workspaces-tab="archived"
            onClick={() => {
              setErrorMsg(null);
              setWorkspaceManageTab("archived");
            }}
            class={`inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md text-[12px] font-medium transition-colors cursor-pointer ${
              activeTab() === "archived"
                ? "bg-white dark:bg-zinc-800 text-zinc-900 dark:text-zinc-100 shadow-xs"
                : "text-zinc-500 dark:text-zinc-400 hover:text-zinc-800 dark:hover:text-zinc-200"
            }`}
          >
            <Archive size={12} />
            <span>{t("leftNav.archivedWorkspacesTab")}</span>
            <span class="font-mono text-[11px] opacity-75">{allArchivedWorkspaces().length}</span>
          </button>
        </div>

        <Show when={allManagedWorkspaces().length + allArchivedWorkspaces().length > 0}>
          <div class="flex items-center gap-1.5 rounded-lg border border-zinc-200/80 dark:border-zinc-800 bg-zinc-50 dark:bg-zinc-900/70 px-2.5 py-1 text-[12px] min-w-[160px] flex-1 max-w-[220px]">
            <Search size={12} class="text-zinc-400 shrink-0" />
            <input
              type="text"
              value={filterQuery()}
              onInput={(e) => setFilterQuery(e.currentTarget.value)}
              placeholder={t("leftNav.searchWorkspacesPlaceholder")}
              class="w-full bg-transparent text-[12px] text-zinc-800 dark:text-zinc-100 placeholder:text-zinc-400 outline-none"
            />
          </div>
        </Show>
      </div>

      <Show when={errorMsg()}>
        <div class="mx-4 mt-2 px-3 py-2 rounded-lg bg-rose-500/10 border border-rose-500/30 text-[12px] text-rose-500">
          {errorMsg()}
        </div>
      </Show>

      <div class="px-4 py-3 space-y-1.5 max-h-[56vh] overflow-y-auto">
        <Show when={activeTab() === "active"}>
          <Show
            when={filteredActive().length > 0}
            fallback={
              <div class="px-4 py-8 text-center text-[12px] text-zinc-400">
                {filterQuery().trim()
                  ? t("leftNav.noMatchingWorkspaces")
                  : t("leftNav.noActiveWorkspaces")}
              </div>
            }
          >
            <For each={filteredActive()}>
              {(item) => {
                const isCurrent = () =>
                  normalizeFolderPath(item.primaryDir) ===
                  normalizeFolderPath(workspace.rootDir);
                return (
                  <div class="flex items-center justify-between gap-2 px-3 py-2 rounded-lg border border-zinc-200/80 dark:border-zinc-800 bg-zinc-50/60 dark:bg-zinc-900/40">
                    <button
                      type="button"
                      onClick={() => {
                        closeWorkspaceModal();
                        void switchWorkspace(item.primaryDir);
                      }}
                      class="flex items-center gap-2.5 min-w-0 flex-1 text-left cursor-pointer"
                    >
                      <FolderIcon open={isCurrent()} color={item.color} />
                      <div class="min-w-0 flex-1">
                        <div class="flex items-center gap-1.5">
                          <span class="text-[13px] font-medium text-zinc-800 dark:text-zinc-100 truncate">
                            {item.name}
                          </span>
                          <Show when={item.folders.length > 1}>
                            <span class="px-1.5 py-0.5 rounded text-[11px] font-medium bg-zinc-200/80 dark:bg-zinc-800 text-zinc-600 dark:text-zinc-400 shrink-0">
                              {t("leftNav.folderCountBadge", { count: item.folders.length })}
                            </span>
                          </Show>
                          <Show when={item.folders.some((f) => f.missing)}>
                            <span class="px-1.5 py-0.5 rounded text-[11px] font-semibold bg-rose-500/15 text-rose-500 shrink-0">
                              {t("leftNav.folderMissingBadge")}
                            </span>
                          </Show>
                        </div>
                        <div class="text-[11px] text-zinc-400 font-mono truncate">
                          {shortenPath(item.primaryDir)}
                        </div>
                      </div>
                    </button>

                    <div class="flex items-center gap-1 shrink-0">
                      <button
                        type="button"
                        onClick={() => openEditWorkspaceModal(item.id || item.primaryDir)}
                        title={t("leftNav.editWorkspace")}
                        class="px-2 py-1 rounded text-[12px] font-medium text-zinc-600 dark:text-zinc-300 hover:bg-zinc-200/70 dark:hover:bg-zinc-800 transition-colors cursor-pointer"
                      >
                        {t("leftNav.editShort")}
                      </button>
                      <button
                        type="button"
                        disabled={busyKey() !== null}
                        onClick={() => void handleArchiveRow(item.key, item.id || item.primaryDir)}
                        title={t("leftNav.archiveWorkspace")}
                        class="px-2 py-1 rounded text-[12px] font-medium text-zinc-600 dark:text-zinc-300 hover:bg-zinc-200/70 dark:hover:bg-zinc-800 disabled:opacity-40 transition-colors cursor-pointer"
                      >
                        {t("leftNav.archiveShort")}
                      </button>
                      <button
                        type="button"
                        disabled={busyKey() !== null}
                        onClick={() => openDeleteWorkspaceModal(item.id || item.primaryDir)}
                        class="px-2 py-1 rounded text-[12px] font-medium text-rose-500 hover:bg-rose-500/10 disabled:opacity-40 transition-colors cursor-pointer"
                      >
                        {t("common.delete")}
                      </button>
                    </div>
                  </div>
                );
              }}
            </For>
          </Show>
        </Show>

        <Show when={activeTab() === "archived"}>
          <Show
            when={filteredArchived().length > 0}
            fallback={
              <div class="px-4 py-8 text-center space-y-1.5">
                <div class="inline-flex h-9 w-9 items-center justify-center rounded-full bg-zinc-100 dark:bg-zinc-800/80 text-zinc-400">
                  <Archive size={16} />
                </div>
                <div class="text-[13px] font-medium text-zinc-700 dark:text-zinc-300">
                  {filterQuery().trim()
                    ? t("leftNav.noMatchingWorkspaces")
                    : t("leftNav.noArchivedWorkspaces")}
                </div>
                <Show when={!filterQuery().trim()}>
                  <p class="text-[12px] text-zinc-400 max-w-[340px] mx-auto leading-relaxed">
                    {t("leftNav.noArchivedWorkspacesDesc")}
                  </p>
                </Show>
              </div>
            }
          >
            <For each={filteredArchived()}>
              {(item) => {
                const archivedDate = () => formatArchivedDate(item.archivedAt);
                return (
                  <div
                    data-archived-workspace-row={item.id || item.primaryDir}
                    class="flex items-center justify-between gap-2 px-3 py-2 rounded-lg border border-zinc-200/80 dark:border-zinc-800 bg-zinc-50/40 dark:bg-zinc-900/30"
                  >
                    <button
                      type="button"
                      disabled={busyKey() !== null}
                      onClick={() =>
                        void handleRestoreRow(item.key, item.id || item.primaryDir, true)
                      }
                      title={t("leftNav.restoreAndOpenHint")}
                      class="flex items-center gap-2.5 min-w-0 flex-1 text-left cursor-pointer disabled:opacity-50"
                    >
                      <FolderIcon open={false} color={item.color} class="w-4 h-4 shrink-0 opacity-70" />
                      <div class="min-w-0 flex-1">
                        <div class="flex items-center gap-1.5">
                          <span class="text-[13px] font-medium text-zinc-700 dark:text-zinc-200 truncate">
                            {item.name}
                          </span>
                          <Show when={item.folders.length > 1}>
                            <span class="px-1.5 py-0.5 rounded text-[11px] font-medium bg-zinc-200/80 dark:bg-zinc-800 text-zinc-600 dark:text-zinc-400 shrink-0">
                              {t("leftNav.folderCountBadge", { count: item.folders.length })}
                            </span>
                          </Show>
                          <Show when={item.folders.some((f) => f.missing)}>
                            <span class="px-1.5 py-0.5 rounded text-[11px] font-semibold bg-rose-500/15 text-rose-500 shrink-0">
                              {t("leftNav.folderMissingBadge")}
                            </span>
                          </Show>
                        </div>
                        <div class="flex items-center gap-2 text-[11px] text-zinc-400 min-w-0">
                          <span class="font-mono truncate">{shortenPath(item.primaryDir)}</span>
                          <Show when={archivedDate()}>
                            <span class="shrink-0 text-zinc-400/80">
                              · {t("leftNav.archivedAtLabel", { date: archivedDate() })}
                            </span>
                          </Show>
                        </div>
                      </div>
                    </button>

                    <div class="flex items-center gap-1 shrink-0">
                      <button
                        type="button"
                        disabled={busyKey() !== null}
                        onClick={() => void handleRestoreRow(item.key, item.id || item.primaryDir, false)}
                        class="inline-flex items-center gap-1 px-2.5 py-1 rounded text-[12px] font-medium text-[var(--accent-primary)] hover:bg-[var(--accent-surface)] disabled:opacity-40 transition-colors cursor-pointer"
                      >
                        <ArchiveRestore size={12.5} />
                        <span>{t("leftNav.restoreWorkspace")}</span>
                      </button>
                      <button
                        type="button"
                        disabled={busyKey() !== null}
                        onClick={() => openDeleteWorkspaceModal(item.id || item.primaryDir)}
                        class="px-2 py-1 rounded text-[12px] font-medium text-rose-500 hover:bg-rose-500/10 disabled:opacity-40 transition-colors cursor-pointer"
                      >
                        {t("common.delete")}
                      </button>
                    </div>
                  </div>
                );
              }}
            </For>
          </Show>
        </Show>
      </div>

      <div class="flex items-center justify-end px-5 py-3 border-t border-zinc-100 dark:border-zinc-800/80 bg-zinc-50/50 dark:bg-zinc-900/40">
        <button
          type="button"
          onClick={closeWorkspaceModal}
          class="px-3.5 py-1.5 rounded-lg text-[13px] font-medium text-zinc-600 dark:text-zinc-400 hover:bg-zinc-200/60 dark:hover:bg-zinc-800 transition-colors cursor-pointer"
        >
          {t("common.close")}
        </button>
      </div>
    </div>
  );
}
