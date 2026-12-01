import { reconcile, unwrap } from "solid-js/store";
import { hoxiAPI } from "../services/api";
import type { SnapshotFileDiff } from "../services/sse-types";
import {
  generateSmartCommitMessage,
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
});
