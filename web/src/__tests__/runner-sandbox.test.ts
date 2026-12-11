import { reconcile, unwrap } from "solid-js/store";
import { hoxiAPI } from "../services/api";
import { appSettings, setAppSettings } from "../store/settings";
import {
  concurrentLocalPeerSessions,
  newIsolatedSession,
  resolveEffectiveSandboxMode,
  switchActiveSessionSandboxMode,
} from "../store/session-sandbox";
import { reconcileSessionsInPlace, replaceSessionFromEvent } from "../store/workspace-sessions";
import { exitSessionWorktree } from "../store/session-lifecycle";
import { setWorkspace, workspace } from "../store/workspace";
import { assertEqual, assertTrue, describe, it } from "./test-harness";
import {
  dismissSharedBranchNotice,
  isSharedBranchNoticeDismissed,
  markSessionDeleted,
  sessionDirectory,
} from "../store/session-query";
import { cancelScheduledWorktreeStatus } from "../store/session-diffs";

async function withFixture(run: () => Promise<void>) {
  const saved = structuredClone(unwrap(workspace));
  const settings = structuredClone(unwrap(appSettings));
  const api = { ...hoxiAPI };
  const documentDescriptor = Object.getOwnPropertyDescriptor(globalThis, "document");
  Object.defineProperty(globalThis, "document", { configurable: true, value: {
    documentElement: { classList: { toggle() {} }, dataset: {}, style: { setProperty() {} } },
  } });
  try {
    setWorkspace({ rootDir: "/runner-project", activeSessionID: null, sessions: [],
      worktreeBySession: {}, statusBySession: {}, hoxiProviders: {} });
    hoxiAPI.getSessionDiff = async () => [];
    hoxiAPI.getWorktreeDiff = async () => [];
    hoxiAPI.getWorktreeStatus = async (sid) => {
      const meta = workspace.worktreeBySession[sid];
      return { sessionID: sid, directory: meta?.directory || "/runner-project", isolated: meta?.isolated || false,
        branch: meta?.branch, dirty: false, changedFiles: 0, uncommittedLines: 0, additions: 0, deletions: 0,
        aheadCount: 0, hasUpstream: false };
    };
    await run();
    await new Promise((resolve) => setTimeout(resolve, 0));
  } finally {
    for (const session of workspace.sessions) cancelScheduledWorktreeStatus(session.id);
    Object.assign(hoxiAPI, api);
    setAppSettings(reconcile(settings));
    setWorkspace(reconcile(saved));
    if (documentDescriptor) Object.defineProperty(globalThis, "document", documentDescriptor);
    else Reflect.deleteProperty(globalThis, "document");
  }
}

describe("local CLI sandbox settings", () => {
  it("forwards explicit discard and branch retention choices to the runner", async () => {
    await withFixture(async () => {
      const id = "ses_cld_discard";
      const choices: boolean[] = [];
      hoxiAPI.setSandboxMode = async (_sid, mode, options) => {
        assertEqual(mode, "local");
        assertEqual(options?.force, true);
        choices.push(options!.keepBranch!);
        return { id, title: "test", runtime: "claude-code", sandboxMode: "local",
          directory: "/runner-project", time: { created: 1, updated: 1 } };
      };
      await exitSessionWorktree(id, false);
      await exitSessionWorktree(id, true);
      assertEqual(choices.join(","), "false,true");
    });
  });

  for (const runtime of ["claude-code", "antigravity"] as const) {
    for (const mode of ["local", "worktree"] as const) {
      it(`${runtime} follows the ${mode} default without extra worktree creation`, async () => {
        await withFixture(async () => {
          setAppSettings("defaultSandboxMode", mode);
          setWorkspace("defaultAI", { model: { providerID: runtime, modelID: "model" }, agent: "plan", effort: "" });
          const id = runtime === "claude-code" ? "ses_cld_mode" : "ses_agy_mode";
          let selected: string | undefined;
          hoxiAPI.createSession = async (_title, directory, options) => {
            assertEqual(directory, "/runner-project");
            assertEqual(options?.runtime, runtime);
            selected = options?.sandboxMode;
            return { id, title: "test", runtime, sandboxMode: mode,
              directory: mode === "worktree" ? `/runner-project/.hoxi/worktrees/${id}` : "/runner-project",
              branch: mode === "worktree" ? `hoxi/${id}` : undefined, time: { created: 1, updated: 1 } };
          };
          hoxiAPI.createWorktree = async () => { throw new Error("runner already provisions its selected directory"); };
          assertEqual(await newIsolatedSession(), id);
          assertEqual(selected, mode);
          assertEqual(workspace.worktreeBySession[id].isolated, mode === "worktree");
          assertEqual(sessionDirectory(id), mode === "worktree" ? `/runner-project/.hoxi/worktrees/${id}` : "/runner-project");
        });
      });
    }

    it(`${runtime} allows a draft to select local mode and an idle session to switch directories`, async () => {
      await withFixture(async () => {
        setWorkspace("defaultAI", { model: { providerID: runtime, modelID: "model" }, agent: "plan", effort: "" });
        setAppSettings("defaultSandboxMode", "worktree");
        await switchActiveSessionSandboxMode("local");
        assertEqual(appSettings.defaultSandboxMode, "local");
        const id = runtime === "claude-code" ? "ses_cld_switch" : "ses_agy_switch";
        setWorkspace({ activeSessionID: id, sessions: [{ id, runtime, sandboxMode: "local", title: "test",
          directory: "/runner-project", time: { created: 1, updated: 1 } }] });
        const calls: string[] = [];
        const directories: Array<string | undefined> = [];
        hoxiAPI.setSandboxMode = async (sid, mode, _options, dir) => {
          assertEqual(sid, id);
          calls.push(mode);
          directories.push(dir);
          return { id, runtime, sandboxMode: mode, title: "test", time: { created: 1, updated: 1 },
            directory: mode === "local" ? "/runner-project" : `/runner-project/.hoxi/worktrees/${id}` };
        };
        await switchActiveSessionSandboxMode("worktree");
        assertTrue(workspace.worktreeBySession[id].isolated);
        await switchActiveSessionSandboxMode("local");
        assertEqual(workspace.worktreeBySession[id].isolated, false);
        assertEqual(sessionDirectory(id), "/runner-project");
        assertEqual(calls.join(","), "worktree,local");
        assertEqual(directories.join(","), `/runner-project,/runner-project/.hoxi/worktrees/${id}`);
        setWorkspace("statusBySession", id, { type: "busy" });
        let error: unknown;
        try { await switchActiveSessionSandboxMode("worktree"); } catch (caught) { error = caught; }
        assertTrue(error instanceof Error);
        assertEqual(calls.length, 2);
      });
    });
  }

  it("keeps local session metadata local when an SSE session snapshot is restored", async () => {
    await withFixture(async () => {
      replaceSessionFromEvent({ id: "ses_cld_restored", runtime: "claude-code", sandboxMode: "local",
        title: "test", directory: "/runner-project", time: { created: 1, updated: 1 } });
      assertEqual(workspace.worktreeBySession.ses_cld_restored.isolated, false);
    });
  });

  it("syncs worktree metadata to local while preserving subtask transcript on SSE update and session list reconciliation", async () => {
    await withFixture(async () => {
      const sseID = "ses_sub_sse_cleanup";
      const listID = "ses_sub_list_cleanup";
      const sampleTurn = {
        info: {
          id: "msg_1",
          sessionID: sseID,
          role: "assistant" as const,
          time: { created: 1, completed: 2 },
        },
        parts: [{ id: "prt_1", sessionID: sseID, messageID: "msg_1", type: "text" as const, text: "subtask done" }],
      };
      setWorkspace({
        rootDir: "/runner-project",
        sessions: [
          {
            id: sseID,
            parentID: "ses_parent",
            runtime: "native",
            sandboxMode: "worktree",
            title: "Convoy · task-a",
            directory: `/runner-project/.hoxi/worktrees/${sseID}`,
            branch: `hoxi/${sseID}`,
            time: { created: 1, updated: 2 },
          },
          {
            id: listID,
            parentID: "ses_parent",
            runtime: "native",
            sandboxMode: "worktree",
            title: "Convoy · task-b",
            directory: `/runner-project/.hoxi/worktrees/${listID}`,
            branch: `hoxi/${listID}`,
            time: { created: 1, updated: 2 },
          },
        ],
        worktreeBySession: {
          __root__: { sessionID: "__root__", isolated: false, directory: "/runner-project", branch: "main", createdAt: "2026-01-01T00:00:00Z" },
          [sseID]: {
            sessionID: sseID,
            isolated: true,
            directory: `/runner-project/.hoxi/worktrees/${sseID}`,
            branch: `hoxi/${sseID}`,
            dirty: true,
            changedFiles: 2,
            createdAt: "2026-01-01T00:00:00Z",
          },
          [listID]: {
            sessionID: listID,
            isolated: true,
            directory: `/runner-project/.hoxi/worktrees/${listID}`,
            branch: `hoxi/${listID}`,
            dirty: true,
            changedFiles: 1,
            createdAt: "2026-01-01T00:00:00Z",
          },
        },
        worktreeDiffsBySession: {
          [sseID]: [{ file: "a.txt", before: "", after: "x", additions: 1, deletions: 0 }],
          [listID]: [{ file: "b.txt", before: "", after: "y", additions: 1, deletions: 0 }],
        },
        messagesBySession: {
          [sseID]: [sampleTurn],
          [listID]: [{ ...sampleTurn, info: { ...sampleTurn.info, sessionID: listID } }],
        },
      });

      // 1. SSE session.updated transitions sseID back to local after post-merge cleanup
      replaceSessionFromEvent({
        id: sseID,
        parentID: "ses_parent",
        runtime: "native",
        sandboxMode: "local",
        title: "Convoy · task-a",
        directory: "/runner-project",
        time: { created: 1, updated: 3 },
      });
      assertEqual(workspace.worktreeBySession[sseID].isolated, false);
      assertEqual(workspace.worktreeBySession[sseID].directory, "/runner-project");
      assertEqual(workspace.worktreeBySession[sseID].dirty, undefined);
      assertEqual(workspace.worktreeDiffsBySession[sseID], undefined);
      assertEqual(sessionDirectory(sseID), "/runner-project");
      assertEqual(workspace.messagesBySession[sseID]?.length, 1);

      // 2. Session list reconciliation transitions listID back to local too
      reconcileSessionsInPlace([
        {
          id: sseID,
          parentID: "ses_parent",
          runtime: "native",
          sandboxMode: "local",
          title: "Convoy · task-a",
          directory: "/runner-project",
          time: { created: 1, updated: 3 },
        },
        {
          id: listID,
          parentID: "ses_parent",
          runtime: "native",
          sandboxMode: "local",
          title: "Convoy · task-b",
          directory: "/runner-project",
          time: { created: 1, updated: 4 },
        },
      ]);
      assertEqual(workspace.worktreeBySession[listID].isolated, false);
      assertEqual(workspace.worktreeBySession[listID].directory, "/runner-project");
      assertEqual(workspace.worktreeBySession[listID].dirty, undefined);
      assertEqual(workspace.worktreeDiffsBySession[listID], undefined);
      assertEqual(sessionDirectory(listID), "/runner-project");
      assertEqual(workspace.messagesBySession[listID]?.length, 1);
    });
  });

  it("lets an explicit local selection override the worktree default", async () => {
    await withFixture(async () => {
      setAppSettings("defaultSandboxMode", "worktree");
      setWorkspace("defaultAI", { model: { providerID: "claude-code", modelID: "model" }, agent: "plan", effort: "" });
      hoxiAPI.createSession = async (_title, _directory, options) => {
        assertEqual(options?.sandboxMode, "local");
        return { id: "ses_cld_override", runtime: "claude-code", sandboxMode: "local", title: "test",
          directory: "/runner-project", time: { created: 1, updated: 1 } };
      };
      const id = await newIsolatedSession(undefined, { isolated: false });
      assertEqual(workspace.worktreeBySession[id].isolated, false);
    });
  });

  it("detects concurrent active local peers on the same branch while ignoring isolated, child, idle, and other-folder tasks", async () => {
    await withFixture(async () => {
      setAppSettings("defaultSandboxMode", "local");
      setWorkspace({
        rootDir: "/runner-project",
        activeSessionID: "ses_local_b",
        sessions: [
          {
            id: "ses_local_a",
            runtime: "native",
            sandboxMode: "local",
            title: "Task A",
            directory: "/runner-project",
            time: { created: 1, updated: 2 },
          },
          {
            id: "ses_local_b",
            runtime: "native",
            sandboxMode: "local",
            title: "Task B",
            directory: "/runner-project",
            time: { created: 1, updated: 3 },
          },
          {
            id: "ses_wt_c",
            runtime: "native",
            sandboxMode: "worktree",
            title: "Isolated C",
            directory: "/runner-project/.hoxi/worktrees/ses_wt_c",
            time: { created: 1, updated: 4 },
          },
          {
            id: "ses_sub_a",
            parentID: "ses_local_a",
            runtime: "native",
            sandboxMode: "local",
            title: "Subagent",
            directory: "/runner-project",
            time: { created: 1, updated: 5 },
          },
          {
            id: "ses_other_repo",
            runtime: "native",
            sandboxMode: "local",
            title: "Other Repo",
            directory: "/other-project",
            time: { created: 1, updated: 6 },
          },
        ],
        statusBySession: {
          ses_local_a: { type: "busy" },
          ses_wt_c: { type: "busy" },
          ses_sub_a: { type: "busy" },
          ses_other_repo: { type: "busy" },
        },
      });

      assertEqual(resolveEffectiveSandboxMode("ses_local_b"), "local");
      assertEqual(resolveEffectiveSandboxMode("ses_wt_c"), "worktree");

      const peersForB = concurrentLocalPeerSessions("ses_local_b");
      assertEqual(peersForB.map((s) => s.id).join(","), "ses_local_a");

      // New thread draft in /runner-project also sees ses_local_a as active local peer
      const peersForDraft = concurrentLocalPeerSessions(null);
      assertEqual(peersForDraft.map((s) => s.id).join(","), "ses_local_a");

      // Dismissing for ["ses_local_a"] hides notice until a new peer becomes active, and cleans up on delete
      assertEqual(isSharedBranchNoticeDismissed("ses_local_b", ["ses_local_a"]), false);
      dismissSharedBranchNotice("ses_local_b", ["ses_local_a"]);
      assertEqual(isSharedBranchNoticeDismissed("ses_local_b", ["ses_local_a"]), true);
      assertEqual(isSharedBranchNoticeDismissed("ses_local_b", ["ses_local_a", "ses_local_d"]), false);

      markSessionDeleted("ses_local_b");
      assertEqual(isSharedBranchNoticeDismissed("ses_local_b", ["ses_local_a"]), false);
    });
  });

  it("detects concurrent active local peers across nested repos without matching prefix-similar siblings", async () => {
    await withFixture(async () => {
      setAppSettings("defaultSandboxMode", "local");
      setWorkspace({
        rootDir: "/runner-project",
        activeSessionID: "ses_nested",
        sessions: [
          {
            id: "ses_parent",
            runtime: "native",
            sandboxMode: "local",
            title: "Parent Repo Task",
            directory: "/runner-project",
            time: { created: 1, updated: 2 },
          },
          {
            id: "ses_nested",
            runtime: "native",
            sandboxMode: "local",
            title: "Nested Theme Task",
            directory: "/runner-project/site/themes/storefront",
            time: { created: 1, updated: 3 },
          },
          {
            id: "ses_sibling_prefix",
            runtime: "native",
            sandboxMode: "local",
            title: "Sibling Prefix Repo",
            directory: "/runner-project-other",
            time: { created: 1, updated: 4 },
          },
        ],
        statusBySession: {
          ses_parent: { type: "busy" },
          ses_nested: { type: "busy" },
          ses_sibling_prefix: { type: "busy" },
        },
      });

      assertEqual(concurrentLocalPeerSessions("ses_nested").map((s) => s.id).join(","), "ses_parent");
      assertEqual(concurrentLocalPeerSessions("ses_parent").map((s) => s.id).join(","), "ses_nested");
      assertEqual(concurrentLocalPeerSessions("ses_sibling_prefix").length, 0);
    });
  });

  it("matches Windows same and nested local peers case-insensitively without matching drive roots or sibling prefixes", async () => {
    await withFixture(async () => {
      setAppSettings("defaultSandboxMode", "local");
      setWorkspace({
        rootDir: "C:\\Users\\Alice\\Repo",
        activeSessionID: "ses_win_child",
        sessions: [
          {
            id: "ses_win_parent",
            runtime: "native",
            sandboxMode: "local",
            title: "Win Parent",
            directory: "C:\\Users\\Alice\\Repo",
            time: { created: 1, updated: 2 },
          },
          {
            id: "ses_win_same_lower",
            runtime: "native",
            sandboxMode: "local",
            title: "Win Same Lower",
            directory: "c:/users/alice/repo/",
            time: { created: 1, updated: 3 },
          },
          {
            id: "ses_win_child",
            runtime: "native",
            sandboxMode: "local",
            title: "Win Child Mixed Case",
            directory: "c:\\users\\ALICE\\repo\\packages\\web",
            time: { created: 1, updated: 4 },
          },
          {
            id: "ses_win_sibling",
            runtime: "native",
            sandboxMode: "local",
            title: "Win Sibling Prefix",
            directory: "C:\\Users\\Alice\\Repo-Other",
            time: { created: 1, updated: 5 },
          },
          {
            id: "ses_win_other_drive",
            runtime: "native",
            sandboxMode: "local",
            title: "Win Other Drive",
            directory: "D:\\Users\\Alice\\Repo",
            time: { created: 1, updated: 6 },
          },
          {
            id: "ses_win_drive_root",
            runtime: "native",
            sandboxMode: "local",
            title: "Win Drive Root",
            directory: "C:\\",
            time: { created: 1, updated: 7 },
          },
        ],
        statusBySession: {
          ses_win_parent: { type: "busy" },
          ses_win_same_lower: { type: "busy" },
          ses_win_child: { type: "busy" },
          ses_win_sibling: { type: "busy" },
          ses_win_other_drive: { type: "busy" },
          ses_win_drive_root: { type: "busy" },
        },
      });

      assertEqual(
        concurrentLocalPeerSessions("ses_win_child").map((s) => s.id).join(","),
        "ses_win_parent,ses_win_same_lower"
      );
      assertEqual(
        concurrentLocalPeerSessions("ses_win_parent").map((s) => s.id).join(","),
        "ses_win_same_lower,ses_win_child"
      );
      assertEqual(concurrentLocalPeerSessions("ses_win_sibling").length, 0);
      assertEqual(concurrentLocalPeerSessions("ses_win_other_drive").length, 0);
      assertEqual(concurrentLocalPeerSessions("ses_win_drive_root").length, 0);
    });
  });

  it("matches Windows UNC backslash and forward-slash share peers case-insensitively without matching bare hosts or sibling shares", async () => {
    await withFixture(async () => {
      setAppSettings("defaultSandboxMode", "local");
      setWorkspace({
        rootDir: "\\\\Filesrv\\TeamShare",
        activeSessionID: "ses_unc_child",
        sessions: [
          {
            id: "ses_unc_parent",
            runtime: "native",
            sandboxMode: "local",
            title: "UNC Parent",
            directory: "\\\\Filesrv\\TeamShare",
            time: { created: 1, updated: 2 },
          },
          {
            id: "ses_unc_child",
            runtime: "native",
            sandboxMode: "local",
            title: "UNC Nested Backslash",
            directory: "\\\\filesrv\\teamshare\\packages\\app",
            time: { created: 1, updated: 3 },
          },
          {
            id: "ses_unc_slash",
            runtime: "native",
            sandboxMode: "local",
            title: "UNC Nested Forward Slash",
            directory: "//FILESRV/TeamShare/packages/",
            time: { created: 1, updated: 4 },
          },
          {
            id: "ses_unc_sibling",
            runtime: "native",
            sandboxMode: "local",
            title: "UNC Sibling Share",
            directory: "\\\\Filesrv\\TeamShare-Other",
            time: { created: 1, updated: 5 },
          },
          {
            id: "ses_unc_bare_host",
            runtime: "native",
            sandboxMode: "local",
            title: "UNC Bare Host",
            directory: "\\\\Filesrv",
            time: { created: 1, updated: 6 },
          },
        ],
        statusBySession: {
          ses_unc_parent: { type: "busy" },
          ses_unc_child: { type: "busy" },
          ses_unc_slash: { type: "busy" },
          ses_unc_sibling: { type: "busy" },
          ses_unc_bare_host: { type: "busy" },
        },
      });

      assertEqual(
        concurrentLocalPeerSessions("ses_unc_child").map((s) => s.id).join(","),
        "ses_unc_parent,ses_unc_slash"
      );
      assertEqual(
        concurrentLocalPeerSessions("ses_unc_parent").map((s) => s.id).join(","),
        "ses_unc_child,ses_unc_slash"
      );
      assertEqual(concurrentLocalPeerSessions("ses_unc_sibling").length, 0);
      assertEqual(concurrentLocalPeerSessions("ses_unc_bare_host").length, 0);
    });
  });
});
