import { createEffect, createMemo, createSignal, For, lazy, Show, Suspense, untrack } from "solid-js";
import { Maximize2, Minimize2 } from "lucide-solid";
import MemoryBankView from "./MemoryBankView";
import FileTreeView from "./FileTreeView";
import SkillsInspectorView from "../skills/SkillsInspectorView";
import TaskOverviewView from "../tasks/TaskOverviewView";
import {
  activeDirectory,
  activeWorkspaceFolders,
  canvasPreview,
  countPendingCollabForProject,
  isSessionBusy,
  loadSchedules,
  setWorkspace,
  unseenScheduleAlertsForWorkspace,
  workspace,
} from "../../store/workspace";
import { collectCycleChangedFiles } from "../timeline/tool-card-state";
import { isWorkSurface, surfaceExtension } from "../layout/surface-extension";
import { t } from "../../i18n";

const PierreDiffViewer = lazy(() => import("./PierreDiffViewer"));
const WebGLTerminal = lazy(() => import("../terminal/WebGLTerminal"));
const BrowserInspector = lazy(() => import("./BrowserInspector"));
const ComputerInspector = lazy(() => import("../computer/ComputerInspector"));
const CanvasPreviewView = lazy(() => import("./CanvasPreviewView"));

type TabID = "diffs" | "memory" | "files" | "skills" | "terminal" | "browser" | "computer" | "tasks" | "preview";

const PRIMARY_TABS: TabID[] = ["diffs", "files", "terminal", "tasks"];
const SECONDARY_TABS: TabID[] = ["preview", "browser", "computer", "memory", "skills"];

export default function InspectorPane() {
  const [visitedTabs, setVisitedTabs] = createSignal<Record<TabID, boolean>>({
    diffs: workspace.inspectorTab === "diffs",
    memory: workspace.inspectorTab === "memory",
    files: workspace.inspectorTab === "files",
    skills: workspace.inspectorTab === "skills",
    terminal: workspace.inspectorTab === "terminal",
    browser: workspace.inspectorTab === "browser",
    computer: workspace.inspectorTab === "computer",
    tasks: workspace.inspectorTab === "tasks",
    preview: workspace.inspectorTab === "preview",
  });
  const [activeCustomTabID, setActiveCustomTabID] = createSignal<string | null>(null);

  const customTabs = createMemo(() =>
    isWorkSurface() && surfaceExtension.customInspectorTabs
      ? surfaceExtension.customInspectorTabs()
      : []
  );

  createEffect(() => {
    const cur = activeCustomTabID();
    if (cur && (workspace.inspectedFilePath || !customTabs().some((item) => item.id === cur))) {
      setActiveCustomTabID(null);
    }
  });

  createEffect(() => {
    const active = workspace.inspectorTab;
    setVisitedTabs((prev) => (prev[active] ? prev : { ...prev, [active]: true }));
  });

  // Refresh badges on open or a directory change. The visible Tasks pane
  // handles its own initial loads, including when entered from another tab.
  const badgeDirectory = createMemo(() => workspace.inspectorOpen ? (activeDirectory() ?? "").trim() : null);
  createEffect(() => {
    const dir = badgeDirectory();
    if (dir === null || untrack(() => workspace.inspectorTab === "tasks" && !activeCustomTabID())) return;
    void loadSchedules().catch(() => {});
    if (dir && surfaceExtension.enabled) surfaceExtension.syncCollabTasks?.(dir);
  });

  createEffect(() => {
    if (!isWorkSurface() || !surfaceExtension.inspectorTabs) return;
    const allowed = new Set([
      ...surfaceExtension.inspectorTabs.primary,
      ...surfaceExtension.inspectorTabs.secondary,
      ...(canvasPreview() ? (["preview"] as TabID[]) : []),
    ]);
    if (!allowed.has(workspace.inspectorTab)) {
      const next = surfaceExtension.inspectorTabs.primary[0] || "files";
      setWorkspace("inspectorTab", next);
    }
  });

  // Secondary panes (preview / memory / skills / browser) stay reachable through the
  // command palette or docking; they join the tab strip once opened, so switching to a
  // primary tab never strands them.
  const tabs = createMemo<Array<{ id: TabID }>>(() => {
    const active = workspace.inspectorTab;
    const visited = visitedTabs();
    const primaryList =
      isWorkSurface() && surfaceExtension.inspectorTabs
        ? surfaceExtension.inspectorTabs.primary
        : PRIMARY_TABS;
    const baseSecondary =
      isWorkSurface() && surfaceExtension.inspectorTabs
        ? surfaceExtension.inspectorTabs.secondary
        : SECONDARY_TABS;
    const secondaryList =
      canvasPreview() && !baseSecondary.includes("preview") && !primaryList.includes("preview")
        ? (["preview", ...baseSecondary] as TabID[])
        : baseSecondary;
    const secondary = secondaryList.filter((id) => id === active || visited[id]);
    return [...primaryList, ...secondary].map((id) => ({ id }));
  });

  const diffCount = createMemo(() => {
    if (!workspace.inspectorOpen) return 0;
    const id = workspace.activeSessionID;
    if (workspace.diffScope === "worktree") {
      return (workspace.worktreeDiffsBySession[id || "__root__"] ?? []).length;
    }
    if (id) {
      const sDiffs = workspace.diffsBySession[id];
      if (sDiffs && sDiffs.length > 0) return sDiffs.length;
      if (workspace.worktreeBySession[id]?.dirty === false && !isSessionBusy(id)) {
        return 0;
      }
      const turns = workspace.messagesBySession[id] ?? [];
      if (turns.length > 0) return collectCycleChangedFiles(turns, id).length;
    }
    const key = id || "__root__";
    return (workspace.diffsBySession[key] ?? []).length;
  });

  const tabLabel = (id: TabID) => {
    switch (id) {
      case "diffs": {
        const count = diffCount();
        return count > 0 ? `${t("inspector.tabs.diffs")} (${count})` : t("inspector.tabs.diffs");
      }
      case "memory":
        return t("inspector.tabs.memory");
      case "files":
        return t("inspector.tabs.files");
      case "skills":
        return t("inspector.tabs.skills");
      case "terminal":
        return t("inspector.tabs.terminal");
      case "computer":
        return t("computer.title");
      case "browser":
        return t("inspector.tabs.browser");
      case "preview":
        return t("inspector.tabs.preview");
      case "tasks": {
        const dir = activeDirectory() || workspace.rootDir;
        const badgeCount =
          countPendingCollabForProject(dir, activeWorkspaceFolders()) +
          unseenScheduleAlertsForWorkspace(dir, workspace.activeProjectID || undefined);
        return badgeCount > 0
          ? `${t("inspector.tabs.tasks")} (${badgeCount})`
          : t("inspector.tabs.tasks");
      }
    }
  };

  return (
    <aside class="h-full w-full flex flex-col bg-transparent">
      <div class="shrink-0 flex items-center gap-1 px-2.5 pt-2 pb-1">
        <div class="flex flex-1 min-w-0 items-center gap-1 overflow-x-auto no-scrollbar">
          <For each={tabs()}>
            {(tab) => (
              <button
                type="button"
                class={`hoxi-press relative shrink-0 whitespace-nowrap rounded-lg px-2.5 py-1 text-xs font-medium cursor-pointer ${
                  !activeCustomTabID() && workspace.inspectorTab === tab.id
                    ? "bg-[var(--accent-surface)] text-[var(--accent-primary)]"
                    : "text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                }`}
                onClick={() => {
                  setActiveCustomTabID(null);
                  setWorkspace("inspectorTab", tab.id);
                }}
              >
                {tabLabel(tab.id)}
              </button>
            )}
          </For>
          <For each={customTabs()}>
            {(ctab) => (
              <button
                type="button"
                class={`hoxi-press relative shrink-0 whitespace-nowrap rounded-lg px-2.5 py-1 text-xs font-medium cursor-pointer ${
                  activeCustomTabID() === ctab.id
                    ? "bg-[var(--accent-surface)] text-[var(--accent-primary)]"
                    : "text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                }`}
                onClick={() => setActiveCustomTabID(ctab.id)}
              >
                {ctab.label}
              </button>
            )}
          </For>
        </div>

        <button
          type="button"
          class={`hoxi-press shrink-0 inline-flex items-center justify-center w-6 h-6 rounded-lg cursor-pointer ${
            workspace.inspectorMaximized
              ? "bg-[var(--accent-surface)] text-[var(--accent-primary)]"
              : "text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
          }`}
          onClick={() => setWorkspace("inspectorMaximized", !workspace.inspectorMaximized)}
          title={
            workspace.inspectorMaximized
              ? t("inspector.tabs.restore")
              : t("inspector.tabs.maximize")
          }
        >
          <Show
            when={workspace.inspectorMaximized}
            fallback={<Maximize2 size={13} />}
          >
            <Minimize2 size={13} />
          </Show>
        </button>
      </div>

      <div class="hoxi-tab-stack selectable-text flex-1 min-h-0">
        <Suspense>
          <Show
            when={!activeCustomTabID()}
            fallback={
              <div class="hoxi-tab-panel h-full" data-active="true">
                {customTabs()
                  .find((item) => item.id === activeCustomTabID())
                  ?.render()}
              </div>
            }
          >
          <Show when={workspace.inspectorOpen && workspace.inspectorTab === "diffs"}>
            <div class="hoxi-tab-panel" data-active="true">
              <PierreDiffViewer />
            </div>
          </Show>
          <Show when={workspace.inspectorOpen && workspace.inspectorTab === "memory"}>
            <div class="hoxi-tab-panel" data-active="true">
              <MemoryBankView />
            </div>
          </Show>
          <Show when={visitedTabs().files}>
            <div class="hoxi-tab-panel" data-active={workspace.inspectorTab === "files" ? "true" : "false"} aria-hidden={workspace.inspectorTab !== "files"}>
              <FileTreeView />
            </div>
          </Show>
          <Show when={workspace.inspectorOpen && workspace.inspectorTab === "skills"}>
            <div class="hoxi-tab-panel" data-active="true">
              <SkillsInspectorView />
            </div>
          </Show>
          <Show when={visitedTabs().terminal}>
            <div class="hoxi-tab-panel" data-active={workspace.inspectorTab === "terminal" ? "true" : "false"} aria-hidden={workspace.inspectorTab !== "terminal"}>
              <WebGLTerminal />
            </div>
          </Show>
          <Show when={workspace.inspectorOpen && workspace.inspectorTab === "browser"}>
            <div class="hoxi-tab-panel" data-active="true">
              <BrowserInspector />
            </div>
          </Show>
          <Show when={workspace.inspectorOpen && workspace.inspectorTab === "computer"}>
            <div class="hoxi-tab-panel" data-active="true">
              <ComputerInspector />
            </div>
          </Show>
          <Show when={workspace.inspectorOpen && workspace.inspectorTab === "tasks"}>
            <div class="hoxi-tab-panel" data-active="true">
              <TaskOverviewView />
            </div>
          </Show>
          <Show when={workspace.inspectorOpen && workspace.inspectorTab === "preview"}>
            <div class="hoxi-tab-panel" data-active="true">
              <CanvasPreviewView />
            </div>
          </Show>
          </Show>
        </Suspense>
      </div>
    </aside>
  );
}
