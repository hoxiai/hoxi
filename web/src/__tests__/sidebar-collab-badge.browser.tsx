import { createEffect, createSignal } from "solid-js";
import { render } from "solid-js/web";
import "../styles.css";
import "../transitions.css";
import CompactHeader from "../components/layout/CompactHeader";
import { AttentionNavView } from "../components/layout/CrossProjectNavView";
import MultiProjectTreeItem from "../components/layout/MultiProjectItem";
import SingleProjectNavView from "../components/layout/SingleProjectNavView";
import type { ProjectNavEntry } from "../components/layout/left-nav-helpers";
import {
  countPendingCollabForProject,
  registerPendingCollabSource,
  setWorkspace,
} from "../store/workspace";
import { assertEqual, assertTrue } from "./test-harness";

const nextFrames = () =>
  new Promise<void>((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve())));

function makeProject(name: string, path: string): ProjectNavEntry {
  return {
    name,
    path,
    color: "#3b82f6",
    folders: [{ path, isPrimary: true }],
    sandboxes: 0,
    vcs: true,
    isPinned: false,
  };
}

export async function runBrowserTest(): Promise<string[]> {
  const projA = makeProject("Alpha", "/repo-collab-alpha");
  const projB = makeProject("Beta", "/repo-collab-beta");
  const allProjects = [projA, projB];

  const originalFetch = window.fetch;
  window.fetch = async () => Response.json([]);
  const [alpha, setAlpha] = createSignal(0);
  const [beta, setBeta] = createSignal(0);
  const restore = registerPendingCollabSource("fixture", {
    countForProject: (path) => path === projA.path ? alpha() : path === projB.path ? beta() : 0,
    totalCount: () => alpha() + beta(),
    projects: () => [
      { directory: projA.path, projectName: "Alpha", count: alpha(), latestUpdatedAt: 1000 },
      { directory: projB.path, projectName: "Beta", count: beta(), latestUpdatedAt: 2500 },
    ],
  });
  setWorkspace({
    rootDir: projA.path,
    activeSessionID: null,
    sessions: [],
    statusBySession: {},
    pendingPermissions: [],
    pendingQuestions: [],
    inspectorOpen: false,
    inspectorTab: "diffs",
  });

  const [inspectorOpen, setInspectorOpen] = createSignal(false);
  const openedTargets: string[] = [];
  const toggledProjects: string[] = [];
  let alphaTrackRuns = 0;
  let betaTrackRuns = 0;

  const host = document.createElement("div");
  host.style.cssText = "width:320px";
  document.body.append(host);

  const dispose = render(
    () => {
      createEffect(() => {
        void countPendingCollabForProject(projA.path);
        alphaTrackRuns++;
      });
      createEffect(() => {
        void countPendingCollabForProject(projB.path);
        betaTrackRuns++;
      });
      return (
      <div>
        <CompactHeader
          leftNavOpen={true}
          onToggleLeftNav={() => {}}
          inspectorOpen={inspectorOpen()}
          onToggleInspector={() => setInspectorOpen((v) => !v)}
          onOpenCommandPalette={() => {}}
        />
        <div data-multi-host>
          <MultiProjectTreeItem
            proj={projA}
            expanded={true}
            isCreating={false}
            isLoadingSessions={false}
            isDraggingThis={false}
            isDropBefore={false}
            isDropAfter={false}
            isArchivedOpen={false}
            filterQuery=""
            cachedSessions={[]}
            pendingSessions={new Set()}
            onPointerDown={() => {}}
            onToggleProject={(p) => toggledProjects.push(p)}
            onToggleArchived={() => {}}
            onCreateThread={() => {}}
            onOpenCollabTasks={(p) => openedTargets.push(p)}
            onSelectSession={() => {}}
            onArchiveSession={() => {}}
            onUnarchiveSession={() => {}}
            onDiscardSession={() => {}}
          />
          <MultiProjectTreeItem
            proj={projB}
            expanded={false}
            isCreating={false}
            isLoadingSessions={false}
            isDraggingThis={false}
            isDropBefore={false}
            isDropAfter={false}
            isArchivedOpen={false}
            filterQuery=""
            cachedSessions={[]}
            pendingSessions={new Set()}
            onPointerDown={() => {}}
            onToggleProject={(p) => toggledProjects.push(p)}
            onToggleArchived={() => {}}
            onCreateThread={() => {}}
            onOpenCollabTasks={(p) => openedTargets.push(p)}
            onSelectSession={() => {}}
            onArchiveSession={() => {}}
            onUnarchiveSession={() => {}}
            onDiscardSession={() => {}}
          />
        </div>
        <div data-single-host>
          <SingleProjectNavView
            allProjects={allProjects}
            filterQuery=""
            pendingSessions={new Set()}
            onOpenCollabTasks={(p) => openedTargets.push(`single:${p}`)}
            onArchive={() => {}}
            onUnarchive={() => {}}
            onDiscard={() => {}}
          />
        </div>
        <div data-attention-host>
          <AttentionNavView
            allProjects={allProjects}
            projectSessions={{}}
            filterQuery=""
            pendingSessions={new Set()}
            onOpenCollabTasks={(p) => openedTargets.push(`attention:${p}`)}
            onSelectSession={() => {}}
            onArchiveSession={() => {}}
            onDiscardSession={() => {}}
          />
        </div>
      </div>
    );
    },
    host,
  );

  try {
    await nextFrames();

    // 1. Zero pending tasks => zero clutter across all views.
    assertEqual(host.querySelector("[data-project-collab-badge]"), null, "no multi-project badge when empty");
    assertEqual(host.querySelector("[data-single-project-collab-badge]"), null, "no single-project badge when empty");
    assertEqual(host.querySelector("[data-other-projects-collab-dot]"), null, "no other-project dot when empty");
    assertEqual(host.querySelector("[data-header-inspector-pending-dot]"), null, "no header dot when empty");
    assertEqual(host.querySelector("[data-attention-collab-section]"), null, "no attention collab section when empty");

    // 2. Tasks arrive in both active Alpha (1 reopened) and collapsed Beta (2 staged).
    setAlpha(1);
    setBeta(2);
    await nextFrames();

    const badgeA = host.querySelector<HTMLButtonElement>(`[data-project-collab-badge="${projA.path}"]`);
    const badgeB = host.querySelector<HTMLButtonElement>(`[data-project-collab-badge="${projB.path}"]`);
    assertTrue(Boolean(badgeA), "active project Alpha shows collab badge");
    assertTrue(Boolean(badgeB), "collapsed inactive project Beta shows collab badge");
    assertEqual(badgeA!.textContent?.trim(), "1");
    assertEqual(badgeB!.textContent?.trim(), "2");

    // Clicking Beta's badge invokes onOpenCollabTasks without toggling project collapse.
    badgeB!.click();
    assertEqual(openedTargets.join(","), projB.path);
    assertEqual(toggledProjects.length, 0, "clicking collab badge must not toggle project row");

    // SingleProjectNavView surfaces Alpha's badge + other-project amber dot for Beta.
    const singleBadge = host.querySelector<HTMLButtonElement>("[data-single-project-collab-badge]");
    assertEqual(singleBadge?.textContent?.trim(), "1");
    assertTrue(Boolean(host.querySelector("[data-other-projects-collab-dot]")));

    // CompactHeader shows pending dot while Inspector is collapsed and hides it when opened.
    assertTrue(Boolean(host.querySelector("[data-header-inspector-pending-dot]")));
    setInspectorOpen(true);
    await nextFrames();
    assertEqual(host.querySelector("[data-header-inspector-pending-dot]"), null);

    // AttentionNavView surfaces both projects and clicks open collab tasks directly.
    const attentionB = host.querySelector<HTMLButtonElement>(`[data-attention-collab-project="${projB.path}"]`);
    assertTrue(Boolean(attentionB));
    attentionB!.click();
    assertTrue(openedTargets.includes(`attention:${projB.path}`));

    // 3. Approving Beta's tasks clears Beta's badge immediately while leaving Alpha untouched
    // and without re-triggering Alpha's per-project reactive subscriber.
    const alphaRunsBefore = alphaTrackRuns;
    const betaRunsBefore = betaTrackRuns;
    setBeta(0);
    await nextFrames();
    assertEqual(host.querySelector(`[data-project-collab-badge="${projB.path}"]`), null);
    assertEqual(host.querySelector(`[data-project-collab-badge="${projA.path}"]`)?.textContent?.trim(), "1");
    assertEqual(host.querySelector("[data-other-projects-collab-dot]"), null);
    assertEqual(alphaTrackRuns, alphaRunsBefore, "updating Beta must not re-run Alpha subscriber");
    assertEqual(betaTrackRuns, betaRunsBefore + 1, "updating Beta re-runs only Beta subscriber");

    return [
      "Project-row collab badges stay hidden when empty, surface pending tasks on collapsed/inactive projects, click through without toggling rows, and sync with SingleProjectNavView, CompactHeader, and AttentionNavView",
    ];
  } finally {
    dispose();
    host.remove();
    restore();
    window.fetch = originalFetch;
  }
}
