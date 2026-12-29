import { reconcile, unwrap } from "solid-js/store";
import { hoxiAPI } from "../services/api";
import type { SnapshotFileDiff } from "../services/sse-types";
import {
  commitWorktreeChanges,
  generateSmartCommitMessage,
  pushWorktreeChanges,
  resolveEffectiveCommitModel,
  uncommittedSessionFiles,
} from "../store/git-commit";
import { setWorkspace, workspace } from "../store/workspace";
import { assertDeepEqual, assertEqual, describe, it } from "./test-harness";

let nextID = 0;

describe("git commit helpers", () => {
  it("passes sessionDirectory(id) when generateSmartCommitMessage fetches uncached worktree diffs", async () => {
    const saved = structuredClone(unwrap(workspace));
    const originalAPI = { ...hoxiAPI };
    const id = `ses_git_commit_${++nextID}`;
    const directory = `/commit-test/.hoxi/worktrees/${id}`;
    const diffs: SnapshotFileDiff[] = [{
      file: "src/task.ts", before: "old\n", after: "new\n", status: "modified",
      additions: 1, deletions: 1,
    }];
    const worktreeDiffCalls: Parameters<typeof hoxiAPI.getWorktreeDiff>[] = [];
    try {
      setWorkspace({
        rootDir: "/unrelated-root",
        activeSessionID: "ses_other",
        globalConfig: {},
        defaultAI: { model: null, agent: "build", effort: "" },
        aiBySession: {},
        providers: [],
        connectedProviders: [],
        sessions: [{
          id, parentID: "fixture-parent", title: "Commit fixture", directory,
          time: { created: 1, updated: 1 },
        }],
      });
      setWorkspace("diffsBySession", reconcile({}));
      hoxiAPI.getWorktreeDiff = async (...args) => {
        worktreeDiffCalls.push(args);
        return diffs;
      };
      const msg = await generateSmartCommitMessage(id);
      assertEqual(msg, "feat(src): update task");
      assertDeepEqual(worktreeDiffCalls, [[id, directory]]);
    } finally {
      Object.assign(hoxiAPI, originalAPI);
      setWorkspace(reconcile(saved));
    }
  });

  it("follows globalConfig.small_model for commit message generation", async () => {
    const saved = structuredClone(unwrap(workspace));
    const originalAPI = { ...hoxiAPI };
    const id = `ses_git_small_${++nextID}`;
    const directory = `/commit-test/.hoxi/worktrees/${id}`;
    const diffs: SnapshotFileDiff[] = [{
      file: "src/feature.ts", before: "old\n", after: "new\n", status: "modified",
      additions: 1, deletions: 1,
    }];
    let capturedModel: { providerID: string; modelID: string } | null = null;
    try {
      setWorkspace({
        rootDir: "/commit-test",
        activeSessionID: id,
        globalConfig: {
          model: "audit-provider/audit-main",
          small_model: "audit-provider/audit-mini",
        },
        defaultAI: {
          model: { providerID: "audit-provider", modelID: "audit-main" },
          agent: "build",
          effort: "",
        },
        aiBySession: {
          [id]: {
            model: { providerID: "audit-provider", modelID: "audit-main" },
            agent: "build",
            effort: "",
          },
        },
        connectedProviders: ["audit-provider"],
        providers: [{
          id: "audit-provider",
          name: "Audit Provider",
          models: {
            "audit-main": { id: "audit-main", name: "Audit Main" },
            "audit-mini": { id: "audit-mini", name: "Audit Mini" },
          },
        }],
        sessions: [{
          id, title: "Small model fixture", directory,
          time: { created: 1, updated: 1 },
        }],
      });
      setWorkspace("diffsBySession", reconcile({ [id]: diffs }));
      hoxiAPI.generateCommitMessage = async (req) => {
        capturedModel = { providerID: req.providerID, modelID: req.modelID };
        return { ok: true, message: "feat(src): update feature" };
      };
      assertDeepEqual(resolveEffectiveCommitModel(), {
        providerID: "audit-provider",
        modelID: "audit-mini",
      });
      const msg = await generateSmartCommitMessage(id, diffs);
      assertDeepEqual(capturedModel, {
        providerID: "audit-provider",
        modelID: "audit-mini",
      });
      assertEqual(msg, "feat(src): update feature");
    } finally {
      Object.assign(hoxiAPI, originalAPI);
      setWorkspace(reconcile(saved));
    }
  });

  it("tracks real worktree diffs via uncommittedSessionFiles", () => {
    const saved = structuredClone(unwrap(workspace));
    try {
      const id = `ses_gate_${++nextID}`;
      const diffs: SnapshotFileDiff[] = [{
        file: "src/a.ts", before: "", after: "x\n", status: "added",
        additions: 1, deletions: 0,
      }];
      setWorkspace("diffsBySession", reconcile({ [id]: diffs }));
      assertDeepEqual(uncommittedSessionFiles(id), diffs, "reads real worktree diffs");
      assertDeepEqual(uncommittedSessionFiles(""), []);
      assertDeepEqual(uncommittedSessionFiles("ses_absent"), []);
    } finally {
      setWorkspace(reconcile(saved));
    }
  });

  it("routes worktree-scope nested-repo commit and push via __root__ while keeping session commits bound", async () => {
    const saved = structuredClone(unwrap(workspace));
    const originalAPI = { ...hoxiAPI };
    const sid = `ses_nested_commit_push_${++nextID}`;
    const rootDir = "/Users/dev/project";
    const nestedDir = "/Users/dev/project/admin";
    const commitCalls: Array<{ sessionID: string; directory?: string; files?: string[] }> = [];
    const pushCalls: Array<{ sessionID: string; directory?: string }> = [];
    try {
      setWorkspace({
        rootDir,
        activeSessionID: sid,
        diffScope: "worktree",
        sessions: [{ id: sid, title: "Nested Commit", directory: rootDir, time: { created: 1, updated: 1 } }],
        worktreeBySession: {
          [sid]: {
            sessionID: sid,
            directory: rootDir,
            isolated: false,
            dirty: true,
            branch: "main",
            createdAt: "2026-12-29T00:00:00Z",
          },
        },
        diffsBySession: {
          [sid]: [{
            file: "admin/src/a.vue",
            repo: "admin",
            repoDir: nestedDir,
            status: "modified",
            additions: 1,
            deletions: 0,
          }],
        },
      });
      hoxiAPI.commitWorktree = async (sessionID, _message, opts) => {
        commitCalls.push({ sessionID, directory: opts?.directory, files: opts?.files });
        return { ok: true, commit: "abc1234" };
      };
      hoxiAPI.pushWorktree = async (sessionID, directory) => {
        pushCalls.push({ sessionID, directory });
        return { ok: true, pushed: true };
      };
      hoxiAPI.getWorktreeStatus = async () => ({
        sessionID: sid,
        directory: rootDir,
        isolated: false,
        dirty: false,
        changedFiles: 0,
        uncommittedLines: 0,
        additions: 0,
        deletions: 0,
      });
      hoxiAPI.getSessionDiff = async () => [];
      hoxiAPI.getMessages = async () => [];

      // 1. Worktree-scope nested repo card commit uses __root__ so it does not collide with session binding.
      await commitWorktreeChanges("feat(admin): worktree commit", { directory: nestedDir });
      assertDeepEqual(commitCalls[0], {
        sessionID: "__root__",
        directory: nestedDir,
        files: undefined,
      });

      // 2. Nested repo card push uses __root__ on the nested directory.
      await pushWorktreeChanges(nestedDir);
      assertDeepEqual(pushCalls[0], {
        sessionID: "__root__",
        directory: nestedDir,
      });

      // 3. Session-scope nested repo commit stays bound to the active session and parent root directory.
      setWorkspace("worktreeBySession", sid, {
        sessionID: sid,
        directory: rootDir,
        isolated: false,
        dirty: true,
        branch: "main",
        createdAt: "2026-12-29T00:00:00Z",
      });
      setWorkspace("diffsBySession", sid, [{
        file: "admin/src/a.vue",
        repo: "admin",
        repoDir: nestedDir,
        status: "modified",
        additions: 1,
        deletions: 0,
      }]);
      setWorkspace("diffScope", "session");
      await commitWorktreeChanges("feat(admin): session commit", {
        directory: rootDir,
        files: ["admin/src/a.vue"],
      });
      assertDeepEqual(commitCalls[1], {
        sessionID: sid,
        directory: rootDir,
        files: ["admin/src/a.vue"],
      });
    } finally {
      Object.assign(hoxiAPI, originalAPI);
      setWorkspace(reconcile(saved));
    }
  });
});
