import { reconcile, unwrap } from "solid-js/store";
import { hoxiAPI } from "../services/api";
import type { WorkspaceProfile } from "../services/api-types";
import {
  archivedSavedWorkspaces,
  archiveWorkspaceProfile,
  isArchivedProjectPath,
  openManageWorkspacesModal,
  requestArchiveWorkspace,
  resolveDefaultProjectDir,
  restoreWorkspaceProfile,
  setWorkspace,
  visibleSavedWorkspaces,
  workspace,
} from "../store/workspace";
import { buildAllProjects } from "../components/layout/left-nav-helpers";
import { assertEqual, describe, it } from "./test-harness";

function makeProfile(
  id: string,
  folders: string[],
  opts?: Partial<WorkspaceProfile>
): WorkspaceProfile {
  return {
    id,
    name: opts?.name ?? id,
    color: opts?.color ?? "#5EA0F7",
    surface: opts?.surface ?? "code",
    archived: opts?.archived,
    archivedAt: opts?.archivedAt,
    folders: folders.map((path, position) => ({
      id: `${id}_${position}`,
      path,
      isPrimary: position === 0,
      position,
    })),
    createdAt: "2026-01-01T00:00:00Z",
    updatedAt: "2026-01-01T00:00:00Z",
  };
}

function withArchiveFixture(run: () => Promise<void> | void): Promise<void> {
  const saved = structuredClone(unwrap(workspace));
  const origArchive = hoxiAPI.archiveWorkspace;
  const origListSessions = hoxiAPI.listSessions;
  const origResolveProject = hoxiAPI.resolveProject;
  const origListWorkspaces = hoxiAPI.listWorkspaces;
  const origListProjects = hoxiAPI.listProjects;
  const origGetSessionStatuses = hoxiAPI.getSessionStatuses;
  const origListPermissions = hoxiAPI.listPermissions;
  const origListQuestions = hoxiAPI.listQuestions;
  const origListAgents = hoxiAPI.listAgents;
  const origGetWorktreeStatus = hoxiAPI.getWorktreeStatus;

  const wsA = makeProfile("ws_a", ["/code/alpha", "/code/shared"], { name: "Alpha" });
  const wsB = makeProfile("ws_b", ["/code/beta", "/code/alpha"], { name: "Beta" });
  const wsC = makeProfile("ws_c", ["/code/gamma"], { name: "Gamma" });

  hoxiAPI.listSessions = async () => [];
  hoxiAPI.resolveProject = async (dir: string) => ({ projectID: "", directory: dir, roots: [dir] });
  hoxiAPI.listWorkspaces = async () => ({ workspaces: unwrap(workspace.savedWorkspaces), dismissed: [] });
  hoxiAPI.listProjects = async () => [];
  hoxiAPI.getSessionStatuses = async () => ({});
  hoxiAPI.listPermissions = async () => [];
  hoxiAPI.listQuestions = async () => [];
  hoxiAPI.listAgents = async () => [];
  hoxiAPI.getWorktreeStatus = async (sid: string, dir?: string) => ({
    sessionID: sid,
    isolated: false,
    directory: dir || "",
    dirty: false,
    changedFiles: 0,
    uncommittedLines: 0,
    additions: 0,
    deletions: 0,
  });

  setWorkspace({
    rootDir: "/code/alpha",
    activeProjectID: wsA.id,
    activeSessionID: null,
    savedWorkspaces: [wsA, wsB, wsC],
    projects: [
      { id: wsA.id, worktree: "/code/alpha", vcs: "git", sandboxes: [], time: { created: 1, updated: 1 } },
      { id: wsB.id, worktree: "/code/beta", vcs: "git", sandboxes: [], time: { created: 1, updated: 1 } },
      { id: wsC.id, worktree: "/code/gamma", vcs: "git", sandboxes: [], time: { created: 1, updated: 1 } },
    ],
    recentProjects: ["/code/alpha", "/code/beta", "/code/gamma"],
    projectOrder: ["/code/alpha", "/code/beta", "/code/gamma"],
    dismissedProjects: [],
    sessions: [],
    sessionIndex: {},
    statusBySession: {},
    workspaceModalMode: null,
    workspaceManageTab: "active",
  });

  return Promise.resolve(run()).finally(() => {
    hoxiAPI.archiveWorkspace = origArchive;
    hoxiAPI.listSessions = origListSessions;
    hoxiAPI.resolveProject = origResolveProject;
    hoxiAPI.listWorkspaces = origListWorkspaces;
    hoxiAPI.listProjects = origListProjects;
    hoxiAPI.getSessionStatuses = origGetSessionStatuses;
    hoxiAPI.listPermissions = origListPermissions;
    hoxiAPI.listQuestions = origListQuestions;
    hoxiAPI.listAgents = origListAgents;
    hoxiAPI.getWorktreeStatus = origGetWorktreeStatus;
    setWorkspace(reconcile(saved));
  });
}

describe("workspace archiving and restoration", () => {
  it("hides archived project from active list without leaking via projects/recents and preserves order on restore", () =>
    withArchiveFixture(async () => {
      hoxiAPI.archiveWorkspace = async (id, archived) => {
        const match = unwrap(workspace.savedWorkspaces).find((w) => w.id === id)!;
        return {
          ...match,
          archived,
          archivedAt: archived ? "2026-06-01T10:00:00Z" : undefined,
        };
      };

      await archiveWorkspaceProfile("ws_b");

      assertEqual(isArchivedProjectPath("ws_b"), true);
      assertEqual(isArchivedProjectPath("/code/beta"), true);
      assertEqual(isArchivedProjectPath("/code/alpha"), false);
      assertEqual(buildAllProjects("code").map((p) => p.workspaceId).join(","), "ws_a,ws_c");
      assertEqual(archivedSavedWorkspaces("code").map((p) => p.id).join(","), "ws_b");
      assertEqual(workspace.rootDir, "/code/alpha");

      // Even if projects or recentProjects still mention the archived directory, buildAllProjects excludes it.
      setWorkspace("recentProjects", ["/code/alpha", "/code/beta", "/code/gamma"]);
      assertEqual(buildAllProjects("code").map((p) => p.workspaceId).join(","), "ws_a,ws_c");

      // Restoring without switchTo keeps the active project and returns ws_b to its original order slot.
      await restoreWorkspaceProfile("ws_b", { switchTo: false });
      assertEqual(isArchivedProjectPath("/code/beta"), false);
      assertEqual(buildAllProjects("code").map((p) => p.workspaceId).join(","), "ws_a,ws_b,ws_c");
      assertEqual(archivedSavedWorkspaces("code").length, 0);
      assertEqual(workspace.rootDir, "/code/alpha");
    }));

  it("switches away when archiving the active project and clears root when the last project is archived", () =>
    withArchiveFixture(async () => {
      let tick = 1;
      hoxiAPI.archiveWorkspace = async (id, archived) => {
        const match = unwrap(workspace.savedWorkspaces).find((w) => w.id === id)!;
        return {
          ...match,
          archived,
          archivedAt: archived ? `2026-06-0${tick++}T10:00:00Z` : undefined,
        };
      };

      await archiveWorkspaceProfile("ws_a");
      assertEqual(workspace.rootDir, "/code/beta");
      assertEqual(resolveDefaultProjectDir("/code/alpha"), "/code/beta");

      await archiveWorkspaceProfile("ws_b");
      assertEqual(workspace.rootDir, "/code/gamma");

      await archiveWorkspaceProfile("ws_c");
      assertEqual(workspace.rootDir, "");
      assertEqual(workspace.activeProjectID, null);
      assertEqual(buildAllProjects("code").length, 0);
      // Archived list is sorted newest archived first.
      assertEqual(archivedSavedWorkspaces("code").map((p) => p.id).join(","), "ws_c,ws_b,ws_a");

      // Restoring when no project is open switches directly to the restored project.
      await restoreWorkspaceProfile("ws_a");
      assertEqual(workspace.rootDir, "/code/alpha");
      assertEqual(buildAllProjects("code").map((p) => p.workspaceId).join(","), "ws_a");
    }));

  it("archives immediately when idle, or opens archive confirmation when tasks are running", () =>
    withArchiveFixture(async () => {
      let archiveCalls = 0;
      hoxiAPI.archiveWorkspace = async (id, archived) => {
        archiveCalls++;
        const match = unwrap(workspace.savedWorkspaces).find((w) => w.id === id)!;
        return { ...match, archived, archivedAt: archived ? "2026-06-01T10:00:00Z" : undefined };
      };

      // Idle project archives in one click without opening a modal.
      await requestArchiveWorkspace("ws_c");
      assertEqual(archiveCalls, 1);
      assertEqual(workspace.workspaceModalMode, null);

      // A running session belonging to ws_a (even in a folder ws_b attaches as secondary)
      // must not block archiving ws_b.
      setWorkspace({
        sessionIndex: {
          ses_alpha_busy: {
            directory: "/code/alpha",
            projectID: "ws_a",
            surface: "code",
            updated: Date.now(),
          },
        },
        statusBySession: { ses_alpha_busy: { type: "busy" } },
      });
      await requestArchiveWorkspace("ws_b");
      assertEqual(archiveCalls, 2);
      assertEqual(workspace.workspaceModalMode, null);
      await restoreWorkspaceProfile("ws_b", { switchTo: false });
      assertEqual(archiveCalls, 3);

      // Project with a running session opens the archive confirmation modal instead.
      setWorkspace({
        sessionIndex: {
          ses_busy: { directory: "/code/beta/.hoxi/worktrees/ses_busy", updated: Date.now() },
        },
        statusBySession: { ses_busy: { type: "busy" } },
      });
      await requestArchiveWorkspace("ws_b");
      assertEqual(archiveCalls, 3);
      assertEqual(workspace.workspaceModalMode, "archive");
      assertEqual(workspace.editingWorkspaceID, "ws_b");
    }));

  it("isolates code and work archived workspaces, supports manage tab opening, and reacts to in-place edits", () =>
    withArchiveFixture(() => {
      const workArchived = makeProfile("ws_work", ["/work/ops"], {
        name: "Ops",
        surface: "work",
        archived: true,
        archivedAt: "2026-06-02T00:00:00Z",
      });
      setWorkspace("savedWorkspaces", [...unwrap(workspace.savedWorkspaces), workArchived]);

      assertEqual(archivedSavedWorkspaces("code").length, 0);
      assertEqual(archivedSavedWorkspaces("work").map((w) => w.id).join(","), "ws_work");
      assertEqual(visibleSavedWorkspaces("work").length, 0);

      // Prime cache, then flip archived in place without changing array length.
      assertEqual(isArchivedProjectPath("/code/gamma"), false);
      setWorkspace("savedWorkspaces", 2, "archived", true);
      assertEqual(isArchivedProjectPath("/code/gamma"), true);

      openManageWorkspacesModal("archived");
      assertEqual(workspace.workspaceModalMode, "manage");
      assertEqual(workspace.workspaceManageTab, "archived");
    }));
});
