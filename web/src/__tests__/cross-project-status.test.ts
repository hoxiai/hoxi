import { reconcile, unwrap } from "solid-js/store";
import { hoxiAPI } from "../services/api";
import type { WorkspaceProfile } from "../services/api-types";
import { countRunningSessionsForProject } from "../components/layout/left-nav-helpers";
import { indexSession } from "../store/session-index";
import {
  applyManagedStatusSnapshot,
  syncSessionStatuses,
} from "../store/session-status-sync";
import { isManagedSession, sessionDirectory } from "../store/session-query";
import { clearSessionPendingApprovals, syncPendingPermissions } from "../store/approval-mode";
import { findQuestionReply, syncPendingQuestions } from "../store/question-answers";
import { countRunningWorkspaceSessions, setWorkspace, workspace } from "../store/workspace";
import { assertEqual, describe, it } from "./test-harness";

describe("cross-project execution status", () => {
  it("restores and clears automatic compaction without ending a busy turn", async () => {
    const saved = structuredClone(unwrap(workspace));
    const original = hoxiAPI.getSessionStatuses;
    const sid = "ses_nat_compact";
    try {
      const request = () => {
        const status = workspace.statusBySession[sid];
        return status?.type === "busy" ? status.compactionRequest : undefined;
      };
      applyManagedStatusSnapshot([sid], {}, {}, { [sid]: 2 });
      assertEqual(request(), 2);
      applyManagedStatusSnapshot([sid], {}, {}, { [sid]: 3 });
      assertEqual(request(), 3);
      hoxiAPI.getSessionStatuses = async () => ({ [sid]: { type: "busy", compactionRequest: 3 } });
      const poll = syncSessionStatuses("/repo");
      applyManagedStatusSnapshot([sid], {}, {}, {});
      await poll;
      assertEqual(request(), undefined);
      assertEqual(workspace.statusBySession[sid]?.type, "busy");
      // When local status is idle/missing, a poll reporting busy+compaction must
      // still transition to busy (while letting SSE own compactionRequest).
      setWorkspace("statusBySession", sid, { type: "idle" });
      await syncSessionStatuses("/repo");
      assertEqual(workspace.statusBySession[sid]?.type, "busy");
      assertEqual(request(), undefined);
    } finally {
      hoxiAPI.getSessionStatuses = original;
      setWorkspace(reconcile(saved));
    }
  });

  it("keeps a running session busy after switching to another project", async () => {
    const saved = structuredClone(unwrap(workspace));
    const originalAPI = { ...hoxiAPI };
    try {
      setWorkspace({
        rootDir: "/repo-b",
        activeProjectID: "prj_b",
        sessions: [
          { id: "ses_hoxi_b", title: "B", directory: "/repo-b", projectID: "prj_b",
            managed: true, time: { created: 1, updated: 1 } },
        ],
        statusBySession: { ses_hoxi_a: { type: "busy" } },
        sessionIndex: {},
      });
      indexSession({ id: "ses_hoxi_a", title: "A", directory: "/repo-a", projectID: "prj_a",
        managed: true, time: { created: 1, updated: 1 } });

      // The project A session is still in the runner's process table.
      applyManagedStatusSnapshot(["ses_hoxi_a"]);
      assertEqual(workspace.statusBySession["ses_hoxi_a"]?.type, "busy");
      assertEqual(sessionDirectory("ses_hoxi_a"), "/repo-a");
      assertEqual(isManagedSession("ses_hoxi_a"), true);

      // A per-directory query for the active project must not clear it.
      hoxiAPI.getSessionStatuses = async (dir) => {
        assertEqual(dir, "/repo-b");
        return { ses_hoxi_b: { type: "idle" } };
      };
      await syncSessionStatuses();
      assertEqual(workspace.statusBySession["ses_hoxi_a"]?.type, "busy");
    } finally {
      Object.assign(hoxiAPI, originalAPI);
      setWorkspace(reconcile(saved));
    }
  });

  it("treats an authoritative snapshot as the idle signal for managed sessions", () => {
    const saved = structuredClone(unwrap(workspace));
    try {
      setWorkspace({
        rootDir: "/repo-b",
        activeProjectID: "prj_b",
        sessions: [],
        statusBySession: { ses_hoxi_a: { type: "busy" } },
        sessionIndex: {},
      });
      indexSession({ id: "ses_hoxi_a", title: "A", directory: "/repo-a", projectID: "prj_a",
        managed: true, time: { created: 1, updated: 1 } });
      applyManagedStatusSnapshot(["ses_hoxi_a"]);
      applyManagedStatusSnapshot([]);
      assertEqual(workspace.statusBySession["ses_hoxi_a"]?.type, "idle");
    } finally {
      setWorkspace(reconcile(saved));
    }
  });

  it("restores stall flags for running sessions from the snapshot", () => {
    const saved = structuredClone(unwrap(workspace));
    try {
      setWorkspace({
        rootDir: "/repo-b",
        activeProjectID: "prj_b",
        sessions: [],
        statusBySession: { ses_hoxi_stalled: { type: "busy" } },
        sessionIndex: {},
      });
      indexSession({ id: "ses_hoxi_stalled", title: "S", directory: "/repo-a", projectID: "prj_a",
        managed: true, time: { created: 1, updated: 1 } });
      applyManagedStatusSnapshot(["ses_hoxi_stalled"], { ses_hoxi_stalled: 1234 });
      assertEqual(workspace.stalledSinceBySession["ses_hoxi_stalled"], 1234);
      applyManagedStatusSnapshot(["ses_hoxi_stalled"]);
      assertEqual(workspace.stalledSinceBySession["ses_hoxi_stalled"], 1234);
    } finally {
      setWorkspace(reconcile(saved));
    }
  });

  it("keeps approvals from other projects while refreshing the active one", async () => {
    const saved = structuredClone(unwrap(workspace));
    const originalAPI = { ...hoxiAPI };
    try {
      setWorkspace({
        rootDir: "/repo-b",
        activeProjectID: "prj_b",
        sessions: [],
        sessionIndex: {},
        statusBySession: {},
        pendingPermissions: [
          { id: "per_a", sessionID: "ses_hoxi_a", permission: "bash", patterns: ["rm -rf build"],
            metadata: {}, always: [] },
        ],
      });
      indexSession({ id: "ses_hoxi_a", title: "A", directory: "/repo-a", projectID: "prj_a",
        managed: true, time: { created: 1, updated: 1 } });
      hoxiAPI.listPermissions = async (dir) => {
        assertEqual(dir, "/repo-b");
        return [];
      };
      await syncPendingPermissions();
      assertEqual(workspace.pendingPermissions.length, 1);
      assertEqual(workspace.pendingPermissions[0].id, "per_a");
    } finally {
      Object.assign(hoxiAPI, originalAPI);
      setWorkspace(reconcile(saved));
    }
  });

  it("keeps and discovers pending questions across projects without dropping foreign questions", async () => {
    const saved = structuredClone(unwrap(workspace));
    const originalAPI = { ...hoxiAPI };
    try {
      setWorkspace({
        rootDir: "/repo-b",
        activeProjectID: "prj_b",
        sessions: [],
        sessionIndex: {},
        statusBySession: { ses_hoxi_a: { type: "busy" } },
        pendingQuestions: [
          {
            id: "que_foreign_idle",
            sessionID: "ses_hoxi_c",
            questions: [],
          },
        ],
      });
      indexSession({
        id: "ses_hoxi_a",
        title: "A",
        directory: "/repo-a",
        projectID: "prj_a",
        managed: true,
        time: { created: 1, updated: 1 },
      });
      indexSession({
        id: "ses_hoxi_c",
        title: "C",
        directory: "/repo-c",
        projectID: "prj_c",
        managed: true,
        time: { created: 1, updated: 1 },
      });
      hoxiAPI.listQuestions = async (dir) => {
        if (dir === "/repo-b") return [];
        if (dir === "/repo-a") {
          return [
            {
              id: "que_a",
              sessionID: "ses_hoxi_a",
              directory: "/repo-a",
              questions: [],
              tool: { messageID: "msg_a", callID: "call_a" },
            },
          ];
        }
        return [];
      };
      await syncPendingQuestions();
      assertEqual(workspace.pendingQuestions.length, 2);
      assertEqual(
        workspace.pendingQuestions.some((q) => q.id === "que_foreign_idle"),
        true
      );
      assertEqual(
        workspace.pendingQuestions.some((q) => q.id === "que_a"),
        true
      );
      assertEqual(findQuestionReply("call_a")?.requestID, "que_a");
    } finally {
      Object.assign(hoxiAPI, originalAPI);
      setWorkspace(reconcile(saved));
    }
  });

  it("never retargets a foreign session at the active project root", () => {
    const saved = structuredClone(unwrap(workspace));
    try {
      setWorkspace({
        rootDir: "/repo-b",
        activeProjectID: "prj_b",
        sessions: [],
        sessionIndex: {},
      });
      indexSession({ id: "ses_hoxi_foreign", title: "F", projectID: "prj_a",
        managed: true, time: { created: 1, updated: 1 } });
      assertEqual(sessionDirectory("ses_hoxi_foreign"), undefined);
      // An unknown id may still fall back to the active root (fresh drafts).
      assertEqual(sessionDirectory("ses_unknown_draft"), "/repo-b");
    } finally {
      setWorkspace(reconcile(saved));
    }
  });

  it("prunes stale approvals for worktree sessions in the refreshed project", async () => {
    const saved = structuredClone(unwrap(workspace));
    const originalAPI = { ...hoxiAPI };
    try {
      setWorkspace({
        rootDir: "/repo-b",
        activeProjectID: "prj_b",
        sessions: [],
        sessionIndex: {},
        statusBySession: {},
        pendingPermissions: [
          {
            id: "per_wt_b",
            sessionID: "ses_hoxi_wt_b",
            permission: "bash",
            patterns: ["python3 run.py"],
            metadata: {},
            always: [],
          },
        ],
      });
      indexSession({
        id: "ses_hoxi_wt_b",
        title: "WT B",
        directory: "/repo-b/.hoxi/worktrees/ses_hoxi_wt_b",
        projectID: "prj_b",
        managed: true,
        time: { created: 1, updated: 1 },
      });
      hoxiAPI.listPermissions = async (dir) => {
        assertEqual(dir, "/repo-b");
        return [];
      };
      await syncPendingPermissions();
      assertEqual(workspace.pendingPermissions.length, 0);
    } finally {
      Object.assign(hoxiAPI, originalAPI);
      setWorkspace(reconcile(saved));
    }
  });

  it("prunes stale approvals whose metadata.cwd is a nested subdirectory and clears approvals when a session becomes idle", async () => {
    const saved = structuredClone(unwrap(workspace));
    const originalAPI = { ...hoxiAPI };
    try {
      setWorkspace({
        rootDir: "/repo-b",
        activeProjectID: "prj_b",
        sessions: [
          {
            id: "ses_hoxi_b",
            title: "B",
            directory: "/repo-b",
            projectID: "prj_b",
            managed: true,
            time: { created: 1, updated: 1 },
          },
        ],
        sessionIndex: {},
        statusBySession: { ses_hoxi_a: { type: "busy" } },
        pendingPermissions: [
          {
            id: "per_subdir_b",
            sessionID: "ses_unindexed_b",
            permission: "bash",
            patterns: ["npm test"],
            metadata: { cwd: "/repo-b/packages/ui" },
            always: [],
          },
          {
            id: "per_busy_a",
            sessionID: "ses_hoxi_a",
            permission: "bash",
            patterns: ["cargo test"],
            metadata: { cwd: "/repo-a/crates/core" },
            always: [],
          },
        ],
        pendingQuestions: [
          {
            id: "que_busy_a",
            sessionID: "ses_hoxi_a",
            questions: [],
          },
        ],
      });
      indexSession({
        id: "ses_hoxi_a",
        title: "A",
        directory: "/repo-a",
        projectID: "prj_a",
        managed: true,
        time: { created: 1, updated: 1 },
      });

      hoxiAPI.listPermissions = async (dir) => {
        if (dir === "/repo-b") return [];
        if (dir === "/repo-a") return [workspace.pendingPermissions[1]];
        return [];
      };
      await syncPendingPermissions();
      assertEqual(workspace.pendingPermissions.length, 1);
      assertEqual(workspace.pendingPermissions[0].id, "per_busy_a");

      // Once ses_hoxi_a transitions to idle in the authoritative snapshot, both its
      // pending permissions and pending questions are cleared immediately.
      applyManagedStatusSnapshot(["ses_hoxi_a"]);
      applyManagedStatusSnapshot([]);
      assertEqual(workspace.pendingPermissions.length, 0);
      assertEqual(workspace.pendingQuestions.length, 0);

      // A finishing child subagent only clears its own pending items, preserving
      // approvals/questions on its still-running parent or sibling subagent.
      setWorkspace("sessions", [
        { id: "ses_root", title: "Root", directory: "/repo-a", time: { created: 1, updated: 1 } },
        { id: "ses_child_1", parentID: "ses_root", title: "C1", directory: "/repo-a", time: { created: 2, updated: 2 } },
        { id: "ses_child_2", parentID: "ses_root", title: "C2", directory: "/repo-a", time: { created: 3, updated: 3 } },
      ]);
      setWorkspace("pendingPermissions", [
        { id: "per_root", sessionID: "ses_root", permission: "bash", patterns: ["a"], metadata: {}, always: [] },
        { id: "per_c1", sessionID: "ses_child_1", permission: "bash", patterns: ["b"], metadata: {}, always: [] },
        { id: "per_c2", sessionID: "ses_child_2", permission: "bash", patterns: ["c"], metadata: {}, always: [] },
      ]);
      clearSessionPendingApprovals("ses_child_1");
      assertEqual(workspace.pendingPermissions.length, 2);
      assertEqual(workspace.pendingPermissions.some((p) => p.id === "per_c1"), false);
      clearSessionPendingApprovals("ses_root");
      assertEqual(workspace.pendingPermissions.length, 0);
    } finally {
      Object.assign(hoxiAPI, originalAPI);
      setWorkspace(reconcile(saved));
    }
  });

  it("attributes running workspace counts by projectID without double-counting shared folders", () => {
    const saved = structuredClone(unwrap(workspace));
    const wsBilling: WorkspaceProfile = {
      id: "ws_billing",
      name: "Billing",
      color: "#5EA0F7",
      surface: "code",
      folders: [{ id: "f_billing", path: "/code/billing", isPrimary: true, position: 0 }],
      createdAt: "",
      updatedAt: "",
    };
    const wsStorefront: WorkspaceProfile = {
      id: "ws_storefront",
      name: "Storefront",
      color: "#5EA0F7",
      surface: "code",
      folders: [
        { id: "f_storefront", path: "/code/storefront", isPrimary: true, position: 0 },
        { id: "f_storefront_billing", path: "/code/billing", isPrimary: false, position: 1 },
      ],
      createdAt: "",
      updatedAt: "",
    };
    try {
      setWorkspace({
        rootDir: "/code/storefront",
        activeProjectID: "ws_storefront",
        savedWorkspaces: [wsBilling, wsStorefront],
        sessions: [],
        sessionIndex: {},
        statusBySession: { ses_billing_1: { type: "busy" } },
        worktreeBySession: {},
      });
      indexSession({
        id: "ses_billing_1",
        title: "Billing task",
        directory: "/code/billing",
        projectID: "ws_billing",
        surface: "code",
        managed: true,
        time: { created: 1, updated: 1 },
      });

      assertEqual(countRunningSessionsForProject("/code/billing", [], wsBilling.folders, "ws_billing"), 1);
      assertEqual(countRunningSessionsForProject("/code/storefront", [], wsStorefront.folders, "ws_storefront"), 0);
      assertEqual(countRunningWorkspaceSessions("ws_billing"), 1);
      assertEqual(countRunningWorkspaceSessions("ws_storefront"), 0);

      // Even a legacy session without projectID in /code/billing belongs to Billing (its primary owner),
      // not to Storefront which only attaches /code/billing as a secondary folder.
      setWorkspace({
        sessionIndex: { ses_legacy_billing: { directory: "/code/billing", updated: 2 } },
        statusBySession: { ses_legacy_billing: { type: "busy" } },
      });
      assertEqual(countRunningSessionsForProject("/code/billing", [], wsBilling.folders, "ws_billing"), 1);
      assertEqual(countRunningSessionsForProject("/code/storefront", [], wsStorefront.folders, "ws_storefront"), 0);

      // Conversely, a session explicitly owned by Storefront counts only under Storefront,
      // even when its execution directory is the shared folder.
      setWorkspace({
        sessionIndex: {},
        statusBySession: { ses_storefront_1: { type: "busy" } },
      });
      indexSession({
        id: "ses_storefront_1",
        title: "Storefront task",
        directory: "/code/billing",
        projectID: "ws_storefront",
        surface: "code",
        managed: true,
        time: { created: 3, updated: 3 },
      });
      assertEqual(countRunningSessionsForProject("/code/storefront", [], wsStorefront.folders, "ws_storefront"), 1);
      assertEqual(countRunningSessionsForProject("/code/billing", [], wsBilling.folders, "ws_billing"), 0);
    } finally {
      setWorkspace(reconcile(saved));
    }
  });

  it("filters surface/archived sessions and rolls running subagents up to their root task", () => {
    const saved = structuredClone(unwrap(workspace));
    const wsStorefront: WorkspaceProfile = {
      id: "ws_storefront",
      name: "Storefront",
      color: "#5EA0F7",
      surface: "code",
      folders: [{ id: "f_storefront", path: "/code/storefront", isPrimary: true, position: 0 }],
      createdAt: "",
      updatedAt: "",
    };
    try {
      const rootSession = {
        id: "ses_root",
        title: "Root",
        directory: "/code/storefront",
        projectID: "ws_storefront",
        surface: "code" as const,
        time: { created: 1, updated: 1 },
      };
      const sub1 = {
        id: "ses_sub_1",
        parentID: "ses_root",
        title: "Sub 1",
        directory: "/code/storefront",
        projectID: "ws_storefront",
        surface: "code" as const,
        time: { created: 2, updated: 2 },
      };
      const sub2 = {
        id: "ses_sub_2",
        parentID: "ses_root",
        title: "Sub 2",
        directory: "/code/storefront",
        projectID: "ws_storefront",
        surface: "code" as const,
        time: { created: 3, updated: 3 },
      };
      const workSession = {
        id: "ses_work",
        title: "Work task",
        directory: "/code/storefront",
        projectID: "ws_storefront",
        surface: "work" as const,
        time: { created: 4, updated: 4 },
      };
      const archivedSession = {
        id: "ses_archived",
        title: "Archived task",
        directory: "/code/storefront",
        projectID: "ws_storefront",
        surface: "code" as const,
        time: { created: 5, updated: 5, archived: 6 },
      };
      const all = [rootSession, sub1, sub2, workSession, archivedSession];

      setWorkspace({
        rootDir: "/code/storefront",
        activeProjectID: "ws_storefront",
        savedWorkspaces: [wsStorefront],
        sessions: all,
        sessionIndex: {},
        statusBySession: {
          ses_root: { type: "busy" },
          ses_sub_1: { type: "busy" },
          ses_sub_2: { type: "busy" },
          ses_work: { type: "busy" },
          ses_archived: { type: "busy" },
        },
        worktreeBySession: {},
      });

      // Sidebar badge counts only non-archived code root tasks (root + 2 subagents = 1).
      assertEqual(countRunningSessionsForProject("/code/storefront", all, wsStorefront.folders, "ws_storefront"), 1);
      // Archive guard still counts running archived code tasks (root + archived = 2), excluding work surface.
      assertEqual(countRunningWorkspaceSessions("ws_storefront"), 2);

      // When root is idle while two subagents are still busy, it still counts as 1 running root task.
      setWorkspace("statusBySession", {
        ses_root: { type: "idle" },
        ses_sub_1: { type: "busy" },
        ses_sub_2: { type: "retry", attempt: 1, message: "retry", next: 0 },
      });
      assertEqual(countRunningSessionsForProject("/code/storefront", all, wsStorefront.folders, "ws_storefront"), 1);
    } finally {
      setWorkspace(reconcile(saved));
    }
  });

  it("counts running sessions in collapsed workspaces from status snapshot metadata", () => {
    const saved = structuredClone(unwrap(workspace));
    const wsBilling: WorkspaceProfile = {
      id: "ws_billing",
      name: "Billing",
      color: "#5EA0F7",
      surface: "code",
      folders: [{ id: "f_billing", path: "/code/billing", isPrimary: true, position: 0 }],
      createdAt: "",
      updatedAt: "",
    };
    const wsStorefront: WorkspaceProfile = {
      id: "ws_storefront",
      name: "Storefront",
      color: "#5EA0F7",
      surface: "code",
      folders: [
        { id: "f_storefront", path: "/code/storefront", isPrimary: true, position: 0 },
        { id: "f_storefront_billing", path: "/code/billing", isPrimary: false, position: 1 },
      ],
      createdAt: "",
      updatedAt: "",
    };
    try {
      setWorkspace({
        rootDir: "/code/billing",
        activeProjectID: "ws_billing",
        savedWorkspaces: [wsBilling, wsStorefront],
        sessions: [],
        sessionIndex: {},
        statusBySession: {},
        worktreeBySession: {},
      });

      applyManagedStatusSnapshot(
        ["ses_bg_root", "ses_bg_sub", "ses_bg_work", "ses_bg_arch"],
        {},
        {},
        {},
        {
          ses_bg_root: { projectID: "ws_storefront", surface: "code" },
          ses_bg_sub: { projectID: "ws_storefront", parentID: "ses_bg_root", surface: "code" },
          ses_bg_work: { projectID: "ws_storefront", surface: "work" },
          ses_bg_arch: { projectID: "ws_storefront", surface: "code", archived: true },
        }
      );

      // Collapsed Storefront (empty cachedSessions and no directories in sessionIndex) shows 1.
      assertEqual(countRunningSessionsForProject("/code/storefront", [], wsStorefront.folders, "ws_storefront"), 1);
      // Billing is unaffected even though Storefront shares /code/billing.
      assertEqual(countRunningSessionsForProject("/code/billing", [], wsBilling.folders, "ws_billing"), 0);
    } finally {
      setWorkspace(reconcile(saved));
    }
  });
});
