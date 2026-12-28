// web/src/components/layout/LeftNav.tsx
import { batch, createEffect, createMemo, createSignal, For, onCleanup, Show, untrack } from "solid-js";
import { Archive, ArrowUpRight, Clock, FolderPlus, Plus, RefreshCw, Search } from "lucide-solid";
import {
  archivedSavedWorkspaces, archiveSession, autoArchiveSweepVersion, createProjectSessionLists,
  discardSession, focusFirstAttentionSession, getCachedProjectSessions, getInitialCodeProjectDir,
  healTransientSidebarProjectMode, isDefaultWorkspacePath, isInvalidProjectPath, isSessionArchived,
  isWorkSurfacePath, mcpGuardAlerts, startNewThreadDraft, normalizeFolderPath, openCreateWorkspaceModal,
  openHandoffModal, openManageWorkspacesModal, openSettingsModal, reorderProjects,
  resolveDefaultProjectDir, resolveRootSessionID, selectSession, setProjectOrder, setWorkspace,
  switchSidebarNavTab, switchWorkspace, unarchiveSession, workspace, workspaceDisplayName,
} from "../../store/workspace";
import type { SessionInfo } from "../../services/sse-types";
import { Icon, Spinner } from "../icons";
import { buildAllProjects, collectPendingApprovalRoots, collectPendingSessionIDs, findProjectDropTarget, resolveActiveRootSessionID, sameProjectNavEntries, sameStringSet, type ProjectNavEntry } from "./left-nav-helpers";
import MultiProjectTreeItem from "./MultiProjectItem";
import SingleProjectNavView from "./SingleProjectNavView";
import { AttentionNavView, RecentTasksNavView, RunningNavView } from "./CrossProjectNavView";
import SidebarModeMenu from "./SidebarModeMenu";
import QuickApprovalPopover, {
  closeQuickApprovalPopover,
  isQuickApprovalPopoverOpen,
  toggleQuickApprovalPopover,
} from "../approval/QuickApprovalPopover";
import { t } from "../../i18n";
import { matchesProjectSessionSearch } from "./session-search";
import { isWorkSurface, surfaceExtension } from "./surface-extension";

const SYNC_MIN_SPIN_MS = 600;
const EMPTY_SESSIONS: SessionInfo[] = [];

export default function LeftNav() {
  const [filterQuery, setFilterQuery] = createSignal("");
  const [showSearch, setShowSearch] = createSignal(false);
  const [creatingForPath, setCreatingForPath] = createSignal<string | null>(null);
  const [creatingGlobal, setCreatingGlobal] = createSignal(false);
  const [syncingLists, setSyncingLists] = createSignal(false);
  let searchInputRef: HTMLInputElement | undefined;
  let pendingBannerRef: HTMLDivElement | undefined;
  const codeExtraView = () => surfaceExtension.codeSidebarExtraView;
  const codeExtraActive = () => !isWorkSurface() && Boolean(codeExtraView()?.active());

  const closeSearch = () => {
    setFilterQuery("");
    setShowSearch(false);
  };

  // Global shortcut: Cmd+N (or Ctrl+N) creates a new thread
  createEffect(() => {
    const handleGlobalKeyDown = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "n" && !e.shiftKey && !e.altKey) {
        const activeTag = (document.activeElement as HTMLElement)?.tagName?.toLowerCase();
        if (activeTag !== "input" && activeTag !== "textarea") {
          e.preventDefault();
          void onCreateGlobalNewThread();
        }
      }
    };
    window.addEventListener("keydown", handleGlobalKeyDown);
    onCleanup(() => window.removeEventListener("keydown", handleGlobalKeyDown));
  });

  const onCreateGlobalNewThread = async () => {
    if (creatingGlobal()) return;
    codeExtraView()?.exit();
    setCreatingGlobal(true);
    try {
      startNewThreadDraft();
    } catch (err) {
      console.error("Failed to create new thread:", err);
    } finally {
      setCreatingGlobal(false);
    }
  };

  // Drag-and-drop state for reordering projects
  const [draggingProjectPath, setDraggingProjectPath] = createSignal<string | null>(null);
  const [dropTarget, setDropTarget] = createSignal<{ path: string; position: "before" | "after" } | null>(null);
  let projectListContainerRef: HTMLDivElement | undefined;
  let suppressNextProjectClick = false;

  // Expanded projects set (by path) for Multi-Project mode
  const [expandedProjects, setExpandedProjects] = createSignal<Set<string>>(
    new Set(
      workspace.rootDir && !isInvalidProjectPath(workspace.rootDir) && !isWorkSurfacePath(workspace.rootDir)
        ? [normalizeFolderPath(workspace.rootDir)]
        : []
    )
  );
  const [expandedArchivedByProject, setExpandedArchivedByProject] = createSignal<Record<string, boolean>>({});
  const sessionLists = createProjectSessionLists();
  const projectSessions = sessionLists.sessions;
  const loadingProjects = sessionLists.loading;
  onCleanup(sessionLists.dispose);

  healTransientSidebarProjectMode();

  createEffect(() => {
    if (isWorkSurface()) return;
    const root = normalizeFolderPath(workspace.rootDir);
    if (!root || isWorkSurfacePath(root)) {
      const fallbackCodeDir = normalizeFolderPath(resolveDefaultProjectDir(""));
      if (fallbackCodeDir && !isWorkSurfacePath(fallbackCodeDir)) {
        void switchWorkspace(fallbackCodeDir, { selectInitial: true });
      }
    }
  });

  createEffect(() => {
    if (isWorkSurface()) return;
    const root = normalizeFolderPath(workspace.rootDir);
    void workspace.sessions.length;
    void workspace.bootstrappingSessions;
    void workspace.activeProjectID;
    if (root && !isInvalidProjectPath(root) && !isWorkSurfacePath(root)) {
      setExpandedProjects((prev) => (prev.has(root) ? prev : new Set([...prev, root])));
      sessionLists.syncActive(root);
    } else {
      const codeDir = getInitialCodeProjectDir();
      if (codeDir && !isInvalidProjectPath(codeDir) && !isWorkSurfacePath(codeDir)) {
        setExpandedProjects((prev) => (prev.has(codeDir) ? prev : new Set([...prev, codeDir])));
      }
    }
  });

  createEffect(() => {
    const rev = autoArchiveSweepVersion();
    if (rev === 0 || isWorkSurface()) return;
    const loadedPaths = Object.keys(untrack(projectSessions));
    const root = normalizeFolderPath(workspace.rootDir);
    const paths = root && !loadedPaths.includes(root) ? [root, ...loadedPaths] : loadedPaths;
    if (paths.length > 0) {
      void sessionLists.refresh(paths);
    }
  });

  const allProjects = createMemo<ProjectNavEntry[]>((prev) =>
    isWorkSurface() ? prev ?? [] : buildAllProjects(), [], { equals: sameProjectNavEntries });

  // Ensure newly discovered projects are recorded into projectOrder so switching projects never scrambles order
  createEffect(() => {
    if (isWorkSurface() || workspace.bootstrappingSessions) return;
    const current = allProjects().map((p) => p.path);
    if (current.length === 0) return;
    const missing = current.filter((p) => !workspace.projectOrder.includes(p));
    if (missing.length > 0) setProjectOrder([...workspace.projectOrder, ...missing]);
  });

  const projectList = createMemo<ProjectNavEntry[]>((prev) => {
    if (isWorkSurface()) return prev ?? [];
    const all = allProjects();
    const q = filterQuery().trim().toLowerCase();
    if (!q) return all;
    return all.filter((item) => {
      const path = normalizeFolderPath(item.path);
      const sessions = path === normalizeFolderPath(workspace.rootDir) && !workspace.bootstrappingSessions
        ? workspace.sessions : projectSessions()[path] || [];
      return matchesProjectSessionSearch(item, sessions, q) || Boolean(loadingProjects()[path]);
    });
  });

  const projectByPath = createMemo(() => new Map(projectList().map((p) => [p.path, p])));
  const projectPaths = createMemo(
    () => projectList().map((p) => p.path),
    [],
    { equals: (a, b) => a.length === b.length && a.every((v, i) => v === b[i]) }
  );

  const pendingSessions = createMemo(() => collectPendingSessionIDs("code"), new Set<string>(), {
    equals: sameStringSet,
  });
  const pendingApprovalRoots = createMemo(() => collectPendingApprovalRoots("code"), new Set<string>(), {
    equals: sameStringSet,
  });
  const pendingApprovalCount = createMemo(() => pendingApprovalRoots().size);
  const hasUnfocusedPendingApproval = createMemo(() => {
    const roots = pendingApprovalRoots();
    if (roots.size === 0) return false;
    const activeRoot = resolveActiveRootSessionID();
    if (!activeRoot) return true;
    for (const id of roots) {
      if (id !== activeRoot) return true;
    }
    return false;
  });
  const isExpanded = (path: string) => expandedProjects().has(normalizeFolderPath(path));

  const loadSessionsForProject = sessionLists.load;

  createEffect(() => {
    if (isWorkSurface()) return;
    const activeRoot = normalizeFolderPath(workspace.rootDir);
    if (activeRoot && workspace.bootstrappingSessions) return;
    void workspace.savedWorkspaces.length;
    const navTab = workspace.sidebarNavTab;
    const mode = workspace.sidebarProjectMode;
    const needAllProjects =
      navTab === "recent" ||
      (navTab === "projects" &&
        (mode === "attention" || mode === "running" || (mode === "multi" && Boolean(filterQuery().trim()))));
    const candidatePaths = needAllProjects
      ? allProjects().map((p) => p.path)
      : Array.from(expandedProjects());
    const currentSessions = untrack(projectSessions);
    const currentLoading = untrack(loadingProjects);
    const unloaded: string[] = [];
    for (const rawPath of candidatePaths) {
      const path = normalizeFolderPath(rawPath);
      if (!path || isInvalidProjectPath(path) || path === activeRoot) continue;
      if (currentLoading[path] || currentSessions[path] !== undefined) continue;
      unloaded.push(path);
    }
    if (unloaded.length > 0) {
      sessionLists.enqueueBackground(unloaded);
    }
  });

  const refreshSessionLists = async () => {
    if (syncingLists()) return;
    setSyncingLists(true);
    const startedAt = Date.now();
    try {
      const activeRoot = normalizeFolderPath(workspace.rootDir);
      const paths = [activeRoot];
      const crossProjectMode =
        workspace.sidebarNavTab === "recent" ||
        workspace.sidebarProjectMode === "attention" ||
        workspace.sidebarProjectMode === "running";
      for (const proj of allProjects()) {
        const clean = normalizeFolderPath(proj.path);
        if (!clean || clean === activeRoot || isInvalidProjectPath(clean)) continue;
        if (projectSessions()[clean] !== undefined || expandedProjects().has(clean) || crossProjectMode) {
          paths.push(clean);
        }
      }
      await sessionLists.refresh(paths);
    } catch (err) {
      console.error("Failed to refresh session lists:", err);
    } finally {
      const remaining = SYNC_MIN_SPIN_MS - (Date.now() - startedAt);
      if (remaining > 0) await new Promise((r) => setTimeout(r, remaining));
      setSyncingLists(false);
    }
  };

  const toggleProject = async (path: string, ev?: MouseEvent) => {
    if (suppressNextProjectClick) {
      suppressNextProjectClick = false;
      return;
    }
    const clean = normalizeFolderPath(path);
    if (!clean) return;
    const isRoot = clean === normalizeFolderPath(workspace.rootDir);
    const clickedChevron = Boolean(
      (ev?.target as HTMLElement | null)?.closest("[data-project-chevron]")
    );
    const next = new Set(expandedProjects());
    if (!isRoot && !(clickedChevron && next.has(clean))) {
      next.add(clean);
      const cached =
        projectSessions()[clean] ?? projectSessions()[path] ?? getCachedProjectSessions(clean);
      let switchPromise: Promise<void> | undefined;
      batch(() => {
        setExpandedProjects(next);
        startNewThreadDraft();
        switchPromise = switchWorkspace(clean, {
          selectInitial: false,
          cachedSessions: cached,
          fastSurfaceSwitch: cached !== undefined,
        });
      });
      await switchPromise;
      return;
    }
    if (next.has(clean)) {
      next.delete(clean);
      setExpandedProjects(next);
    } else {
      next.add(clean);
      setExpandedProjects(next);
      if (!isRoot && projectSessions()[clean] === undefined && !loadingProjects()[clean]) {
        await loadSessionsForProject(clean);
      }
    }
  };

  const onProjectPointerDown = (ev: PointerEvent, fromPath: string) => {
    if (ev.button !== 0 || (ev.target as HTMLElement | null)?.closest("button")) return;
    const startY = ev.clientY;
    let isDragging = false;
    let rafId: number | null = null;
    let latestClientY = startY;

    const updateDropTarget = () => {
      rafId = null;
      if (!isDragging || !projectListContainerRef) return;
      const next = findProjectDropTarget(projectListContainerRef, latestClientY, fromPath);
      setDropTarget((prev) => {
        if (!prev && !next) return prev;
        if (prev && next && prev.path === next.path && prev.position === next.position) return prev;
        return next;
      });
    };

    const handlePointerMove = (moveEv: PointerEvent) => {
      latestClientY = moveEv.clientY;
      if (!isDragging) {
        if (Math.abs(moveEv.clientY - startY) < 5) return;
        isDragging = true;
        setDraggingProjectPath(fromPath);
      }
      if (rafId === null) {
        rafId = requestAnimationFrame(updateDropTarget);
      }
    };

    const handlePointerUp = () => {
      if (rafId !== null) {
        cancelAnimationFrame(rafId);
        rafId = null;
      }
      window.removeEventListener("pointermove", handlePointerMove);
      window.removeEventListener("pointerup", handlePointerUp);
      window.removeEventListener("pointercancel", handlePointerUp);
      if (!isDragging) return;
      suppressNextProjectClick = true;
      setTimeout(() => { suppressNextProjectClick = false; }, 80);
      const target = dropTarget();
      if (target && target.path !== fromPath) {
        reorderProjects(allProjects().map((p) => p.path), fromPath, target.path, target.position);
      }
      setDraggingProjectPath(null);
      setDropTarget(null);
    };

    window.addEventListener("pointermove", handlePointerMove);
    window.addEventListener("pointerup", handlePointerUp);
    window.addEventListener("pointercancel", handlePointerUp);
  };

  const toggleArchivedForProject = (path: string) =>
    setExpandedArchivedByProject((prev) => ({ ...prev, [path]: !prev[path] }));

  const onCreateThreadInProject = async (e: MouseEvent, path: string) => {
    e.stopPropagation();
    if (creatingForPath()) return;
    const normPath = normalizeFolderPath(path);
    setCreatingForPath(path);
    try {
      const switching = Boolean(normPath && normPath !== normalizeFolderPath(workspace.rootDir));
      const cached = switching
        ? projectSessions()[normPath] ?? projectSessions()[path] ?? getCachedProjectSessions(normPath)
        : undefined;
      let switchPromise: Promise<void> | undefined;
      batch(() => {
        setExpandedProjects((prev) => (prev.has(normPath) ? prev : new Set([...prev, normPath])));
        startNewThreadDraft();
        if (switching) {
          switchPromise = switchWorkspace(normPath, {
            selectInitial: false,
            cachedSessions: cached,
            fastSurfaceSwitch: cached !== undefined,
          });
        }
      });
      if (switchPromise) await switchPromise;
    } catch (err) {
      console.error("Failed to create thread in project:", err);
    } finally {
      setCreatingForPath(null);
    }
  };

  const onSelectSessionInProject = async (path: string, sessionID: string) => {
    const normPath = normalizeFolderPath(path);
    if (normPath && normPath !== normalizeFolderPath(workspace.rootDir)) {
      const cached =
        projectSessions()[normPath] ?? projectSessions()[path] ?? getCachedProjectSessions(normPath);
      await switchWorkspace(normPath, {
        selectInitial: false,
        targetSessionID: sessionID,
        cachedSessions: cached,
        fastSurfaceSwitch: cached !== undefined,
      });
      return;
    }
    await selectSession(sessionID);
  };

  const onOpenCollabTasks = async (path: string) => {
    const normPath = normalizeFolderPath(path);
    setWorkspace({ inspectorOpen: true, inspectorTab: "tasks" });
    if (!normPath || normPath === normalizeFolderPath(workspace.rootDir)) return;
    const cached = projectSessions()[normPath] ?? projectSessions()[path] ?? getCachedProjectSessions(normPath);
    let switchPromise: Promise<void> | undefined;
    batch(() => {
      setExpandedProjects((prev) => (prev.has(normPath) ? prev : new Set([...prev, normPath])));
      switchPromise = switchWorkspace(normPath, { selectInitial: true, cachedSessions: cached, fastSurfaceSwitch: cached !== undefined });
    });
    await switchPromise;
  };

  const onArchiveInProject = async (projPath: string, ev: MouseEvent, sessionID: string) => {
    ev.stopPropagation();
    const normPath = normalizeFolderPath(projPath);
    const now = Date.now();
    sessionLists.updateSession(normPath, sessionID, (s) => ({ ...s, time: { ...s.time, archived: now } }));
    await archiveSession(sessionID, normPath);
  };

  const onUnarchiveInProject = async (projPath: string, ev: MouseEvent, sessionID: string) => {
    ev.stopPropagation();
    const normPath = normalizeFolderPath(projPath);
    sessionLists.updateSession(normPath, sessionID, (s) => {
      const nextTime = { ...s.time };
      delete nextTime.archived;
      return { ...s, time: nextTime };
    });
    await unarchiveSession(sessionID, normPath);
  };

  const onDiscardInProject = async (projPath: string, ev: MouseEvent, sessionID: string) => {
    ev.stopPropagation();
    const normPath = normalizeFolderPath(projPath);
    sessionLists.updateSession(normPath, sessionID, () => null);
    await discardSession(sessionID, true, normPath);
  };

  const currentWorkspaceName = createMemo(() => workspaceDisplayName(workspace.rootDir));
  const archivedProjectCount = createMemo(() => archivedSavedWorkspaces("code").length);
  const hasAnyActiveSession = createMemo(() => {
    if (workspace.sessions.some((s) => !isSessionArchived(s))) return true;
    const byProject = projectSessions();
    for (const list of Object.values(byProject)) {
      if (list.some((s) => !isSessionArchived(s))) return true;
    }
    return false;
  });

  return (
    <aside class="relative h-full w-full flex flex-col bg-transparent pl-2 select-none">
      <Show when={surfaceExtension.enabled && surfaceExtension.renderLeftNav}>
        <div class={isWorkSurface() ? "flex-1 min-h-0 flex flex-col" : "hidden"}>
          {surfaceExtension.renderLeftNav!()}
        </div>
      </Show>
      <div class={isWorkSurface() && surfaceExtension.renderLeftNav ? "hidden" : "flex-1 min-h-0 flex flex-col"}>
      {/* Unified Minimal Header: New Thread + Mode Switcher + Search + New Workspace */}
      <div class="pl-1.5 pr-2.5 pt-1 pb-1.5 flex items-center justify-between gap-1 shrink-0">
        <div class="group/newthread relative flex min-w-0 items-center">
          <button
            type="button"
            onClick={onCreateGlobalNewThread}
            disabled={creatingGlobal()}
            class="inline-flex items-center gap-2 rounded-lg px-2 py-1.5 text-[var(--text-primary)] hover:bg-[var(--bg-hover)] transition-colors cursor-pointer min-w-0"
            title={
              currentWorkspaceName()
                ? `${t("leftNav.newThread")} (${currentWorkspaceName()})`
                : t("leftNav.newThread")
            }
          >
            <Show
              when={!creatingGlobal()}
              fallback={<Spinner class="w-3.5 h-3.5 text-[var(--accent-primary)] shrink-0" />}
            >
              <Icon name="new-session" size="small" class="text-[var(--accent-primary)] shrink-0" />
            </Show>
            <span class="text-[13px] font-medium truncate">{t("leftNav.newThread")}</span>
          </button>
          <button
            type="button"
            onClick={() => void refreshSessionLists()}
            disabled={syncingLists()}
            title={t("leftNav.syncSessions")}
            aria-label={t("leftNav.syncSessions")}
            class="inline-flex h-[22px] w-[22px] shrink-0 items-center justify-center rounded-md text-[var(--text-muted)] opacity-0 transition-opacity hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] group-hover/newthread:opacity-100 group-focus-within/newthread:opacity-100 [@media(hover:none)]:opacity-100 cursor-pointer"
          >
            <RefreshCw size={12.5} class={syncingLists() ? "animate-spin" : ""} />
          </button>
        </div>

        <div class="flex items-center gap-0.5 shrink-0">
          {/* Quick Toggle: Recent Tasks */}
          <button
            type="button"
            aria-pressed={!codeExtraActive() && workspace.sidebarNavTab === "recent"}
            aria-label={t("leftNav.recentTasks")}
            onClick={() => {
              codeExtraView()?.exit();
              switchSidebarNavTab(workspace.sidebarNavTab === "recent" ? "projects" : "recent");
            }}
            class={`inline-flex h-[26px] w-[26px] shrink-0 items-center justify-center rounded-lg transition-colors cursor-pointer ${
              !codeExtraActive() && workspace.sidebarNavTab === "recent"
                ? "bg-[var(--accent-surface)] text-[var(--accent-primary)]"
                : "text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
            }`}
            title={t("leftNav.recentTasks")}
          >
            <Clock size={14} class="block shrink-0" />
          </button>

          {/* Sidebar Project Layout Switcher (Multi / Single / Running / Attention / Import / Extra) */}
          <SidebarModeMenu pendingApprovalCount={pendingApprovalCount} />

          <button
            type="button"
            aria-pressed={showSearch()}
            aria-label={t("leftNav.filterPlaceholder")}
            onClick={() => {
              if (showSearch()) {
                closeSearch();
              } else {
                setShowSearch(true);
                requestAnimationFrame(() => searchInputRef?.focus());
              }
            }}
            class={`inline-flex h-[26px] w-[26px] shrink-0 items-center justify-center rounded-lg transition-colors cursor-pointer ${
              showSearch()
                ? "bg-[var(--accent-surface)] text-[var(--accent-primary)]"
                : "text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
            }`}
            title={t("leftNav.filterPlaceholder")}
          >
            <Search size={14} class="block shrink-0" />
          </button>
          <button
            type="button"
            onClick={() => openCreateWorkspaceModal()}
            class="inline-flex h-[26px] w-[26px] shrink-0 items-center justify-center rounded-lg text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] transition-colors cursor-pointer"
            title={t("leftNav.newWorkspace")}
          >
            <FolderPlus size={14} class="block shrink-0" />
          </button>
        </div>
      </div>

      <Show
        when={!codeExtraActive()}
        fallback={
          <div class="flex flex-1 min-h-0 flex-col overflow-hidden pr-1">
            {codeExtraView()?.renderNav()}
          </div>
        }
      >
      {/* Pending Approvals Quick Entry (in-place review popover + optional jump) */}
      <Show when={hasUnfocusedPendingApproval() && !(workspace.sidebarNavTab === "projects" && workspace.sidebarProjectMode === "attention")}>
        <div class="pl-1.5 pr-2.5 pb-1.5 shrink-0">
          <div
            ref={pendingBannerRef}
            class={`w-full flex items-center rounded-lg border transition-colors overflow-hidden ${
              isQuickApprovalPopoverOpen({ surface: "code", unfocusedOnly: true })
                ? "border-[var(--status-warning)]/60 bg-[var(--status-warning)]/15"
                : "border-[var(--status-warning)]/30 bg-[var(--status-warning)]/10"
            }`}
          >
            <button
              type="button"
              aria-expanded={isQuickApprovalPopoverOpen({ surface: "code", unfocusedOnly: true })}
              title={t("leftNav.quickReviewTooltip")}
              onClick={() => {
                if (pendingBannerRef) {
                  toggleQuickApprovalPopover(pendingBannerRef, {
                    surface: "code",
                    unfocusedOnly: true,
                  });
                }
              }}
              class="flex-1 min-w-0 flex items-center justify-between gap-2 hover:bg-[var(--status-warning)]/10 pl-2.5 pr-2 py-1.5 text-[12px] text-[var(--text-primary)] transition-colors cursor-pointer"
            >
              <span class="inline-flex items-center gap-2 min-w-0">
                <span class="h-2 w-2 rounded-full bg-[var(--status-warning)] animate-pulse shrink-0" />
                <span class="font-medium truncate">
                  {t("leftNav.pendingApprovalsBanner", { count: pendingApprovalCount() })}
                </span>
              </span>
              <span class="shrink-0 text-[11px] font-medium text-[var(--status-warning)]">
                {t("leftNav.quickReviewApprovals")}
              </span>
            </button>
            <button
              type="button"
              onClick={() => {
                closeQuickApprovalPopover();
                focusFirstAttentionSession(undefined, undefined, { surface: "code" });
                const root = normalizeFolderPath(workspace.rootDir);
                if (root && !isInvalidProjectPath(root) && !isDefaultWorkspacePath(root)) {
                  setExpandedProjects((prev) => (prev.has(root) ? prev : new Set([...prev, root])));
                }
              }}
              title={t("leftNav.viewPendingApprovals")}
              aria-label={t("leftNav.viewPendingApprovals")}
              class="inline-flex h-full shrink-0 items-center justify-center border-l border-[var(--status-warning)]/25 px-2 py-1.5 text-[var(--status-warning)] hover:bg-[var(--status-warning)]/15 transition-colors cursor-pointer"
            >
              <ArrowUpRight size={13} />
            </button>
          </div>
        </div>
      </Show>

      {/* Collapsible Search Filter */}
      <Show when={showSearch()}>
        <div class="pl-2 pr-3 pb-2 shrink-0">
          <div class="flex items-center gap-1.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-inset)] px-2.5 py-1.5 text-[12px]">
            <Icon name="magnifying-glass" size="small" class="text-[var(--text-muted)] shrink-0" />
            <input
              ref={(el) => {
                searchInputRef = el;
              }}
              type="text"
              placeholder={t("leftNav.filterPlaceholder")}
              value={filterQuery()}
              onInput={(e) => setFilterQuery(e.currentTarget.value)}
              onKeyDown={(e) => {
                if (e.key === "Escape") {
                  e.preventDefault();
                  closeSearch();
                }
              }}
              class="w-full bg-transparent text-[12px] text-[var(--text-primary)] placeholder:text-[var(--text-faint)] outline-none"
            />
            <button
              type="button"
              onClick={() => {
                if (filterQuery()) {
                  setFilterQuery("");
                  searchInputRef?.focus();
                } else {
                  closeSearch();
                }
              }}
              class="text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer shrink-0"
            >
              <Icon name="close-small" size="small" />
            </button>
          </div>
        </div>
      </Show>

      {/* MODE A: MULTI-PROJECT TREE */}
      <Show when={workspace.sidebarNavTab === "projects" && workspace.sidebarProjectMode === "multi"}>
        <div
          ref={projectListContainerRef}
          class="sidebar-scroll hoxi-view-enter flex-1 min-h-0 overflow-y-auto pl-1 pr-2 py-1 space-y-1"
        >
          <For each={projectPaths()}>
            {(projPath) => {
              const proj = () => projectByPath().get(projPath)!;
              const normPath = normalizeFolderPath(projPath);
              const isRootProj = () => normPath === normalizeFolderPath(workspace.rootDir);
              const cached = createMemo(
                () => projectSessions()[normPath] ?? projectSessions()[projPath] ?? EMPTY_SESSIONS
              );
              return (
                <MultiProjectTreeItem
                  proj={proj()}
                  expanded={isExpanded(projPath) || Boolean(filterQuery().trim())}
                  isCreating={creatingForPath() === projPath}
                  isLoadingSessions={
                    Boolean(loadingProjects()[normPath]) ||
                    (isRootProj() &&
                      workspace.bootstrappingSessions &&
                      workspace.sessions.length === 0 &&
                      cached().length === 0)
                  }
                  isDraggingThis={draggingProjectPath() === projPath}
                  isDropBefore={dropTarget()?.path === projPath && dropTarget()?.position === "before"}
                  isDropAfter={dropTarget()?.path === projPath && dropTarget()?.position === "after"}
                  isArchivedOpen={Boolean(expandedArchivedByProject()[projPath]) || Boolean(filterQuery().trim())}
                  filterQuery={filterQuery()}
                  cachedSessions={cached()}
                  pendingSessions={pendingSessions()}
                  onPointerDown={onProjectPointerDown}
                  onToggleProject={(p, ev) => void toggleProject(p, ev)}
                  onToggleArchived={toggleArchivedForProject}
                  onCreateThread={(e, p) => void onCreateThreadInProject(e, p)}
                  onOpenCollabTasks={(p) => void onOpenCollabTasks(p)}
                  onSelectSession={(p, id) => void onSelectSessionInProject(p, id)}
                  onArchiveSession={(p, ev, id) => void onArchiveInProject(p, ev, id)}
                  onUnarchiveSession={(p, ev, id) => void onUnarchiveInProject(p, ev, id)}
                  onDiscardSession={(p, ev, id) => onDiscardInProject(p, ev, id)}
                />
              );
            }}
          </For>

          {/* Bottom + New Workspace & Import External Task (shown on empty workspaces; always reachable via SidebarModeMenu & ⌘K) */}
          <Show when={allProjects().length === 0 || (!workspace.bootstrappingSessions && !hasAnyActiveSession())}>
            <div class="pt-1 space-y-0.5">
              <Show when={allProjects().length === 0}>
                <button
                  type="button"
                  onClick={() => openCreateWorkspaceModal()}
                  class="w-full flex items-center gap-2 rounded-lg px-2.5 py-1.5 text-[12px] text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)]/60 transition-colors cursor-pointer"
                  title={t("leftNav.newWorkspace")}
                >
                  <FolderPlus size={13.5} class="shrink-0 text-[var(--accent-primary)]" />
                  <span>{t("leftNav.newWorkspace")}</span>
                </button>
                <Show when={archivedProjectCount() > 0}>
                  <button
                    type="button"
                    onClick={() => openManageWorkspacesModal("archived")}
                    class="w-full flex items-center gap-2 rounded-lg px-2.5 py-1.5 text-[12px] text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)]/60 transition-colors cursor-pointer"
                  >
                    <Archive size={13.5} class="shrink-0 text-[var(--text-muted)]" />
                    <span>{t("leftNav.viewArchivedWorkspaces", { count: archivedProjectCount() })}</span>
                  </button>
                </Show>
              </Show>
              <button
                type="button"
                onClick={() => openHandoffModal()}
                class="w-full flex items-center gap-2 rounded-lg px-2.5 py-1.5 text-[12px] text-[var(--text-faint)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)]/60 transition-colors cursor-pointer"
                title={t("leftNav.handoffTooltip")}
              >
                <Plus size={13.5} class="shrink-0 text-[var(--accent-primary)]" />
                <span>{t("leftNav.handoffBtn")}</span>
              </button>
            </div>
          </Show>
        </div>
      </Show>

      {/* MODE B: ATTENTION INBOX (approvals / completed / paused) */}
      <Show when={workspace.sidebarNavTab === "projects" && workspace.sidebarProjectMode === "attention"}>
        <AttentionNavView
          allProjects={allProjects()}
          projectSessions={projectSessions()}
          filterQuery={filterQuery()}
          pendingSessions={pendingSessions()}
          onOpenCollabTasks={(p) => void onOpenCollabTasks(p)}
          onSelectSession={(p, id) => void onSelectSessionInProject(p, id)}
          onArchiveSession={(p, ev, id) => void onArchiveInProject(p, ev, id)}
          onDiscardSession={(p, ev, id) => onDiscardInProject(p, ev, id)}
        />
      </Show>

      {/* MODE C: RUNNING TASKS BY PROJECT */}
      <Show when={workspace.sidebarNavTab === "projects" && workspace.sidebarProjectMode === "running"}>
        <RunningNavView
          allProjects={allProjects()}
          projectSessions={projectSessions()}
          filterQuery={filterQuery()}
          pendingSessions={pendingSessions()}
          onSelectSession={(p, id) => void onSelectSessionInProject(p, id)}
          onArchiveSession={(p, ev, id) => void onArchiveInProject(p, ev, id)}
          onDiscardSession={(p, ev, id) => onDiscardInProject(p, ev, id)}
        />
      </Show>

      {/* MODE D: SINGLE-PROJECT FOCUSED VIEW */}
      <Show when={workspace.sidebarNavTab === "projects" && workspace.sidebarProjectMode === "single"}>
        <SingleProjectNavView
          allProjects={allProjects()}
          filterQuery={filterQuery()}
          pendingSessions={pendingSessions()}
          onOpenCollabTasks={(p) => void onOpenCollabTasks(p)}
          onArchive={(ev, id) => void onArchiveInProject(workspace.rootDir, ev, id)}
          onUnarchive={(ev, id) => void onUnarchiveInProject(workspace.rootDir, ev, id)}
          onDiscard={(ev, id) => onDiscardInProject(workspace.rootDir, ev, id)}
        />
      </Show>

      {/* RECENT TASKS TAB (bounded cross-project stream) */}
      <Show when={workspace.sidebarNavTab === "recent"}>
        <RecentTasksNavView
          allProjects={allProjects()}
          projectSessions={projectSessions()}
          isLoading={workspace.bootstrappingSessions || Object.values(loadingProjects()).some(Boolean)}
          filterQuery={filterQuery()}
          pendingSessions={pendingSessions()}
          onSelectSession={(p, id) => void onSelectSessionInProject(p, id)}
          onArchiveSession={(p, ev, id) => void onArchiveInProject(p, ev, id)}
          onDiscardSession={(p, ev, id) => onDiscardInProject(p, ev, id)}
        />
      </Show>
      </Show>
      </div>

      {surfaceExtension.renderAccountMenu?.() ?? (
        <button type="button" onClick={() => openSettingsModal(mcpGuardAlerts().length > 0 ? "extensions" : "general")}
          title={mcpGuardAlerts().length > 0 ? t("approval.mcpGuardAlertBadgeTitle", { count: mcpGuardAlerts().length }) : t("settings.modalTitle")}
          class="mt-auto flex items-center gap-2 rounded-lg px-3 py-2 text-[12.5px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] cursor-pointer">
          <Icon name="settings-gear" size="small" />
          <span class="truncate">{t("settings.modalTitle")}</span>
          <Show when={mcpGuardAlerts().length > 0}>
            <span class="ml-auto rounded-full border border-[var(--danger-border)] bg-[var(--danger-surface)] px-1.5 py-0.5 font-mono text-[10.5px] font-semibold leading-none text-[var(--danger-text)]">{mcpGuardAlerts().length}</span>
          </Show>
        </button>
      )}
      <QuickApprovalPopover />
    </aside>
  );
}
