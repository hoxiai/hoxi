// web/src/components/layout/SingleProjectNavView.tsx
import { batch, createEffect, createMemo, createSelector, createSignal, For, onCleanup, Show } from "solid-js";
import { Portal } from "solid-js/web";
import { Presence } from "../motion/Presence";
import ComputerActivityMark from "../computer/ComputerActivityMark";
import { Archive, Inbox, Plus, Pencil, Layers } from "lucide-solid";
import {
  activeWorkspaceFolders,
  archivedSavedWorkspaces,
  countPendingCollabForProject,
  countPendingCollabTotal,
  getCachedProjectSessions,
  isSessionArchived,
  normalizeFolderPath,
  openCreateWorkspaceModal,
  openEditWorkspaceModal,
  openHandoffModal,
  openManageWorkspacesModal,
  partitionCodeSessions,
  selectSession,
  setWorkspace,
  sortSessionsByActivity,
  switchWorkspace,
  workspace,
  workspaceDisplayName,
  workspaceIdentityColor,
} from "../../store/workspace";
import { Icon, Spinner } from "../icons";
import {
  basename,
  FolderIcon,
  resolveActiveRootSessionID,
  shortenPath,
  type ProjectNavEntry,
} from "./left-nav-helpers";
import { SessionNavItem } from "./SessionNavItem";
import { useAnchoredPopover } from "./anchored-popover";
import { WorkspaceActionMenu } from "./MultiProjectItem";
import { t } from "../../i18n";
import { ArchivedSessionsDrawer, SessionHistoryList, useSessionHistory } from "./SessionHistory";
import { matchesSessionSearch } from "./session-search";
import { isWorkSurface } from "./surface-extension";

export default function SingleProjectNavView(props: {
  allProjects: ProjectNavEntry[];
  filterQuery: string;
  pendingSessions: Set<string>;
  onOpenCollabTasks?: (path: string) => void;
  onArchive: (ev: MouseEvent, sessionID: string) => void;
  onUnarchive: (ev: MouseEvent, sessionID: string) => void;
  onDiscard: (ev: MouseEvent, sessionID: string) => Promise<void> | void;
}) {
  const [projectMenuOpen, setProjectMenuOpen] = createSignal(false);
  const [dropdownFilter, setDropdownFilter] = createSignal("");
  const [showArchived, setShowArchived] = createSignal(false);
  const [menuRef, setMenuRef] = createSignal<HTMLDivElement | undefined>();
  let buttonRef: HTMLButtonElement | undefined;
  const anchored = useAnchoredPopover({
    anchor: () => buttonRef,
    panel: () => (projectMenuOpen() ? menuRef() : undefined),
    align: "start",
  });

  createEffect(() => {
    if (!projectMenuOpen()) return;
    const handleClick = (e: MouseEvent) => {
      const target = e.target as Node;
      const menu = menuRef();
      if (menu && !menu.contains(target) && buttonRef && !buttonRef.contains(target)) {
        setProjectMenuOpen(false);
      }
    };
    window.addEventListener("pointerdown", handleClick);
    onCleanup(() => window.removeEventListener("pointerdown", handleClick));
  });

  const currentProjectName = createMemo(() => workspaceDisplayName(workspace.rootDir));
  const currentProjectColor = createMemo(() => workspaceIdentityColor(workspace.rootDir));
  const currentFolders = createMemo(() => activeWorkspaceFolders());
  const archivedCount = createMemo(() => archivedSavedWorkspaces("code").length);
  const currentPendingCollab = createMemo(() => {
    if (isWorkSurface()) return 0;
    return countPendingCollabForProject(workspace.rootDir, currentFolders());
  });
  const otherProjectsPendingCollab = createMemo(() => {
    if (isWorkSurface()) return 0;
    return Math.max(0, countPendingCollabTotal() - currentPendingCollab());
  });
  const isSelectedSession = createSelector<string | null, string>(() => resolveActiveRootSessionID());

  const dropdownProjectList = createMemo(() => {
    const q = dropdownFilter().trim().toLowerCase();
    if (!q) return props.allProjects;
    return props.allProjects.filter(
      (item) =>
        item.name.toLowerCase().includes(q) ||
        item.path.toLowerCase().includes(q) ||
        item.folders.some((f) => f.path.toLowerCase().includes(q))
    );
  });

  const codeProjection = createMemo(() => partitionCodeSessions(workspace.sessions));
  const subagentsByRoot = () => codeProjection().subagentsByRoot;

  const filteredSessions = createMemo(() => {
    const q = props.filterQuery.trim();
    const raw = sortSessionsByActivity(codeProjection().roots);
    if (!q) return raw;
    const byRoot = subagentsByRoot();
    return raw.filter((s) => matchesSessionSearch(s, q, byRoot.get(s.id)));
  });

  const history = useSessionHistory(
    () => filteredSessions().filter((s) => !isSessionArchived(s)),
    () => workspace.rootDir,
    () => props.pendingSessions,
    () => props.filterQuery,
    subagentsByRoot
  );

  const archivedSessions = createMemo(() => filteredSessions().filter((s) => isSessionArchived(s)));

  const onSelectProjectSingle = async (path: string) => {
    const clean = normalizeFolderPath(path);
    if (!clean || clean === normalizeFolderPath(workspace.rootDir)) {
      setProjectMenuOpen(false);
      return;
    }
    const wasNewThreadDraft = workspace.activeSessionID === null;
    const cached = getCachedProjectSessions(clean);
    let switchPromise: Promise<void> | undefined;
    batch(() => {
      setProjectMenuOpen(false);
      switchPromise = switchWorkspace(clean, {
        selectInitial: !wasNewThreadDraft,
        cachedSessions: cached,
        fastSurfaceSwitch: cached !== undefined,
      });
    });
    await switchPromise;
  };

  const inspectFolder = (folderPath: string) => {
    setWorkspace("activeInspectorFolder", folderPath);
    setWorkspace("inspectorTab", "files");
    setWorkspace("inspectorOpen", true);
  };

  return (
    <>
      {/* Project Switcher Row + Workspace Settings + New Session */}
      <div class="pl-1.5 pr-2.5 pb-1.5 flex items-center gap-0.5">
        <button
          ref={buttonRef}
          type="button"
          onClick={() => setProjectMenuOpen((v) => !v)}
          class="flex-1 min-w-0 flex items-center justify-between gap-1.5 rounded-lg px-2 py-1.5 hover:bg-[var(--bg-hover)] transition-colors cursor-pointer text-left"
          title={
            currentFolders().length > 1
              ? currentFolders().map((f) => shortenPath(f.path)).join("\n")
              : shortenPath(workspace.rootDir || "—")
          }
        >
          <div class="flex items-center gap-1.5 min-w-0 flex-1">
            <FolderIcon
              open={true}
              color={currentProjectColor()}
              class="w-3.5 h-3.5 shrink-0"
            />
            <span class="truncate text-[15px] font-semibold text-[var(--text-primary)]">
              {currentProjectName() || t("timeline.selectFolder")}
            </span>
            <ComputerActivityMark directory={workspace.rootDir} />
            <Show when={currentFolders().length > 1}>
              <span class="shrink-0 rounded px-1.5 py-0.2 text-[11px] font-mono bg-[var(--bg-inset)] text-[var(--text-muted)]">
                {currentFolders().length}
              </span>
            </Show>
          </div>
          <div class="flex items-center gap-1 shrink-0">
            <Show when={otherProjectsPendingCollab() > 0}>
              <span
                data-other-projects-collab-dot
                class="h-1.5 w-1.5 rounded-full bg-[var(--warn)] shrink-0"
                title={t("leftNav.pendingCollabOtherProjects", { count: otherProjectsPendingCollab() })}
              />
            </Show>
            <Icon
              name="chevron-down"
              size="small"
              class={`text-[var(--text-muted)] transition-transform duration-150 ${
                projectMenuOpen() ? "rotate-180" : ""
              }`}
            />
          </div>
        </button>

        <Show when={currentPendingCollab() > 0}>
          <button
            type="button"
            data-single-project-collab-badge
            onClick={() => props.onOpenCollabTasks?.(workspace.rootDir)}
            class="shrink-0 inline-flex items-center gap-1 rounded-md border border-[var(--warn-border)]/75 bg-[var(--warn-surface)] px-1.5 py-0.5 text-[11px] font-mono font-medium tabular-nums text-[var(--warn-text)] hover:border-[var(--warn)] transition-colors cursor-pointer"
            title={t("leftNav.pendingCollabInProject", { count: currentPendingCollab() })}
            aria-label={t("leftNav.pendingCollabInProject", { count: currentPendingCollab() })}
          >
            <Inbox size={10.5} class="shrink-0" />
            <span>{currentPendingCollab()}</span>
          </button>
        </Show>

        <Show when={workspace.rootDir}><WorkspaceActionMenu
          dirOrWorkspaceID={workspace.rootDir}
          alwaysVisible={true}
        /></Show>
      </div>

      {/* Multi-Folder Pills when active workspace has >1 folder */}
      <Show when={currentFolders().length > 1}>
        <div class="pl-2 pr-3 pb-1.5 flex flex-wrap gap-1">
          <For each={currentFolders()}>
            {(folder) => (
              <button
                type="button"
                onClick={() => inspectFolder(folder.path)}
                title={folder.path}
                class="inline-flex items-center gap-1 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-inset)]/70 px-1.5 py-0.5 text-[12px] font-mono text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] transition-colors cursor-pointer"
              >
                <FolderIcon
                  open={folder.isPrimary}
                  color={currentProjectColor()}
                  class="w-2.5 h-2.5 shrink-0"
                />
                <span class="truncate max-w-[110px]">{basename(folder.path)}</span>
              </button>
            )}
          </For>
        </div>
      </Show>

      {/* Floating Project Switcher Popover */}
      <Presence when={projectMenuOpen()}>
        {(state) => (
        <Portal>
          <div
            ref={setMenuRef}
            data-state={state()}
            class="hoxi-popover fixed w-[248px] max-w-[calc(100vw-16px)] rounded-xl border border-[var(--border-strong)] bg-[var(--bg-elevated)] p-1.5 z-[100]"
            style={{ ...anchored.positionStyle(), "--hoxi-origin": "top right" }}
          >
            <div class="mb-1 px-1">
              <div class="flex items-center gap-1.5 rounded-lg bg-[var(--bg-inset)] px-2 py-1 text-[12px]">
                <Icon name="magnifying-glass" size="small" class="text-[var(--text-muted)]" />
                <input
                  type="text"
                  placeholder={t("leftNav.switchProject")}
                  value={dropdownFilter()}
                  onInput={(e) => setDropdownFilter(e.currentTarget.value)}
                  class="w-full bg-transparent text-[12px] text-[var(--text-primary)] placeholder:text-[var(--text-faint)] outline-none"
                />
              </div>
            </div>

            <div class="max-h-56 overflow-y-auto space-y-0.5">
              <For each={dropdownProjectList()}>
                {(proj) => {
                  const isActive = () =>
                    normalizeFolderPath(proj.path) ===
                    normalizeFolderPath(workspace.rootDir);
                  const projPendingCollab = createMemo(() =>
                    countPendingCollabForProject(proj.path, proj.folders)
                  );
                  return (
                    <button
                      type="button"
                      onClick={() => void onSelectProjectSingle(proj.path)}
                      class={`w-full flex items-center justify-between gap-2 rounded-lg px-2 py-1.5 text-left transition-colors cursor-pointer ${
                        isActive()
                          ? "bg-[var(--bg-selected)] text-[var(--text-primary)] font-medium"
                          : "text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]/60 hover:text-[var(--text-primary)]"
                      }`}
                      title={shortenPath(proj.path)}
                    >
                      <div class="flex items-center gap-1.5 min-w-0">
                        <FolderIcon
                          open={isActive()}
                          color={proj.color}
                          class="w-3.5 h-3.5 shrink-0"
                        />
                        <span class="truncate text-[13px]">{proj.name}</span>
                        <ComputerActivityMark projectID={proj.workspaceId} directory={proj.path} />
                        <Show when={projPendingCollab() > 0}>
                          <span
                            data-dropdown-project-collab-badge={proj.path}
                            class="shrink-0 inline-flex items-center gap-1 rounded border border-[var(--warn-border)]/75 bg-[var(--warn-surface)] px-1.5 py-0.2 text-[11px] font-mono font-medium tabular-nums text-[var(--warn-text)]"
                            title={t("leftNav.pendingCollabInProject", { count: projPendingCollab() })}
                          >
                            <Inbox size={10} class="shrink-0" />
                            <span>{projPendingCollab()}</span>
                          </span>
                        </Show>
                        <Show when={proj.folders.length > 1}>
                          <span class="shrink-0 rounded px-1.5 py-0.2 text-[11px] font-mono bg-[var(--bg-inset)] text-[var(--text-muted)]">
                            {proj.folders.length}
                          </span>
                        </Show>
                      </div>
                      <Show when={isActive()}>
                        <Icon name="check-small" size="small" class="text-[var(--accent-primary)]" />
                      </Show>
                    </button>
                  );
                }}
              </For>
            </div>

            <div class="mt-1 pt-1 border-t border-[var(--border-subtle)]/60 space-y-0.5">
              <Show when={workspace.rootDir}>
                <button
                  type="button"
                  onClick={() => {
                    setProjectMenuOpen(false);
                    openEditWorkspaceModal(workspace.rootDir);
                  }}
                  class="w-full flex items-center gap-2 rounded-lg px-2 py-1.5 text-left text-[12px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
                >
                  <Pencil size={12} />
                  <span>{t("leftNav.editWorkspace")}</span>
                </button>
              </Show>
              <button
                type="button"
                onClick={() => {
                  setProjectMenuOpen(false);
                  openCreateWorkspaceModal();
                }}
                class="w-full flex items-center gap-2 rounded-lg px-2 py-1.5 text-left text-[12px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
              >
                <Plus size={12} />
                <span>{t("leftNav.newWorkspace")}</span>
              </button>
              <button
                type="button"
                onClick={() => {
                  setProjectMenuOpen(false);
                  openManageWorkspacesModal("active");
                }}
                class="w-full flex items-center gap-2 rounded-lg px-2 py-1.5 text-left text-[12px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
              >
                <Layers size={12} />
                <span>{t("leftNav.manageWorkspaces")}</span>
              </button>
              <button
                type="button"
                data-single-project-archived-workspaces
                onClick={() => {
                  setProjectMenuOpen(false);
                  openManageWorkspacesModal("archived");
                }}
                class="w-full flex items-center justify-between gap-2 rounded-lg px-2 py-1.5 text-left text-[12px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
              >
                <span class="inline-flex items-center gap-2 min-w-0">
                  <Archive size={12} class="shrink-0" />
                  <span class="truncate">{t("leftNav.archivedWorkspaces")}</span>
                </span>
                <Show when={archivedCount() > 0}>
                  <span class="shrink-0 rounded-full bg-[var(--bg-inset)] px-1.5 py-0.2 font-mono text-[10.5px] font-medium text-[var(--text-muted)]">
                    {archivedCount()}
                  </span>
                </Show>
              </button>
            </div>
          </div>
        </Portal>
        )}
      </Presence>

      {/* Chronological Session Stream */}
      <div class="sidebar-scroll hoxi-view-enter flex-1 min-h-0 overflow-y-auto pl-1 pr-2 pb-4 space-y-3">
        <Show
          when={history.sessions().length > 0}
          fallback={
            <div class="px-3 py-6 flex items-center justify-center gap-1.5 text-[12px] text-[var(--text-faint)]">
              <Show when={workspace.bootstrappingSessions} fallback={<span>{t("leftNav.noThreads")}</span>}>
                <Spinner class="w-3.5 h-3.5" />
                <span>{t("common.loading")}</span>
              </Show>
            </div>
          }
        >
          <SessionHistoryList history={history} grouped>
                  {(session) => (
                    <SessionNavItem
                      session={session}
                      active={isSelectedSession(session.id)}
                      canDelete={true}
                      isArchived={false}
                      showBranchIcon={true}
                      pendingSessions={props.pendingSessions}
                      subagents={subagentsByRoot().get(session.id)}
                      filterQuery={props.filterQuery}
                      onSelect={() => void selectSession(session.id)}
                      onArchive={props.onArchive}
                      onDiscard={props.onDiscard}
                    />
                  )}
          </SessionHistoryList>
        </Show>

        <ArchivedSessionsDrawer
          projectKey={workspace.rootDir || "__single__"}
          sessions={archivedSessions()}
          open={showArchived() || Boolean(props.filterQuery.trim())}
          filterQuery={props.filterQuery}
          bordered={true}
          onToggle={() => setShowArchived((v) => !v)}
        >
          {(session) => (
            <SessionNavItem
              session={session}
              active={isSelectedSession(session.id)}
              canDelete={true}
              isArchived={true}
              showBranchIcon={true}
              pendingSessions={props.pendingSessions}
              onSelect={() => void selectSession(session.id)}
              onUnarchive={props.onUnarchive}
              onDiscard={props.onDiscard}
            />
          )}
        </ArchivedSessionsDrawer>

        {/* Bottom + Import External Task (shown only when current project has no sessions yet) */}
        <Show when={!workspace.bootstrappingSessions && codeProjection().roots.length === 0}>
          <div class="pt-1">
            <button
              type="button"
              onClick={() => openHandoffModal()}
              class="w-full flex items-center gap-2 rounded-lg px-2 py-1.5 text-[12px] text-[var(--text-faint)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)]/60 transition-colors cursor-pointer"
              title={t("leftNav.handoffTooltip")}
            >
              <Plus size={13.5} class="shrink-0 text-[var(--accent-primary)]" />
              <span>{t("leftNav.handoffBtn")}</span>
            </button>
          </div>
        </Show>
      </div>
    </>
  );
}
