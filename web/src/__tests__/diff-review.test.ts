import { reconcile, unwrap } from "solid-js/store";
import { hoxiAPI, type WorktreeDiffReviewRequest } from "../services/api";
import type { SnapshotFileDiff } from "../services/sse-types";
import {
  applySelectedReviewFindingsAsComments,
  buildDiffReviewFixPrompt,
  clearDiffFileSelection,
  collectRecallSearchDirectories,
  commitWorktreeChanges,
  diffReviewCriticalCount,
  diffReviewState,
  fetchWorktreeVerifyState,
  filterSelectedDiffs,
  forgetSessionDiffReview,
  forgetWorktreeVerifyState,
  hasPartialDiffSelection,
  isDiffFileSelected,
  isDiffReviewStale,
  isWorktreeTestFreshPass,
  removeSessionsFromStore,
  resolveDiffReviewModel,
  runIndependentDiffReview,
  setSelectedDiffReviewModel,
  setWorktreeVerifyState,
  setWorkspace,
  startWorktreeVerify,
  stopWorktreeVerifyRun,
  toggleDiffFileSelected,
  toggleDiffFilesBatch,
  toggleDiffReviewFinding,
  watchWorktreeVerify,
  worktreeVerifyState,
  workspace,
} from "../store/workspace";
import { assertDeepEqual, assertEqual, describe, it } from "./test-harness";

let nextID = 0;

function seedProviders(sessionID: string) {
  setWorkspace({
    rootDir: "/review-test",
    activeSessionID: sessionID,
    globalConfig: {},
    defaultAI: {
      model: { providerID: "anthropic", modelID: "claude-sonnet-4-6" },
      agent: "build",
      effort: "",
    },
    aiBySession: {
      [sessionID]: {
        model: { providerID: "anthropic", modelID: "claude-sonnet-4-6" },
        agent: "build",
        effort: "",
      },
    },
    connectedProviders: ["anthropic", "openai", "codex-cli"],
    providers: [
      {
        id: "anthropic",
        name: "Anthropic",
        models: {
          "claude-sonnet-4-6": { id: "claude-sonnet-4-6", name: "Claude Sonnet 4.6" },
        },
      },
      {
        id: "openai",
        name: "OpenAI",
        models: {
          "gpt-5.4-mini": { id: "gpt-5.4-mini", name: "GPT-5.4 Mini" },
          "gpt-5.4": { id: "gpt-5.4", name: "GPT-5.4" },
        },
      },
      {
        id: "codex-cli",
        name: "Codex CLI",
        source: "runner",
        models: {
          "codex-max": { id: "codex-max", name: "Codex Max" },
        },
      },
    ],
    sessions: [
      {
        id: sessionID,
        title: "Implement review gate",
        directory: "/review-test",
        time: { created: 1, updated: 1 },
      },
    ],
  });
}

describe("independent diff review and verify gate state", () => {
  it("prefers a strong cross-family HTTP model and excludes CLI runner providers", () => {
    const saved = structuredClone(unwrap(workspace));
    const sid = `ses_review_model_${++nextID}`;
    try {
      seedProviders(sid);
      const resolved = resolveDiffReviewModel(sid);
      assertDeepEqual(resolved.model, { providerID: "openai", modelID: "gpt-5.4" });
      assertEqual(resolved.isCrossModel, true);
      assertEqual(
        resolved.groups.some((g) => g.providerID === "codex-cli"),
        false
      );

      // Explicit user model override is preserved verbatim.
      setSelectedDiffReviewModel(sid, "anthropic/claude-sonnet-4-6");
      const overridden = resolveDiffReviewModel(sid);
      assertDeepEqual(overridden.model, {
        providerID: "anthropic",
        modelID: "claude-sonnet-4-6",
      });
      assertEqual(overridden.isCrossModel, false);
    } finally {
      forgetSessionDiffReview(sid);
      setWorkspace(reconcile(saved));
    }
  });

  it("runs independent review, selects critical/warning findings, detects staleness, and promotes to comments", async () => {
    const saved = structuredClone(unwrap(workspace));
    const originalAPI = { ...hoxiAPI };
    const sid = `ses_review_run_${++nextID}`;
    const initialDiffs: SnapshotFileDiff[] = [
      {
        file: "internal/worktree/diff_review.go",
        status: "modified",
        additions: 18,
        deletions: 2,
        stamp: "v1",
      },
    ];
    const capturedReqs: WorktreeDiffReviewRequest[] = [];
    try {
      seedProviders(sid);
      setWorkspace("reviewCommentsBySession", reconcile({}));
      hoxiAPI.reviewWorktreeDiff = async (req) => {
        capturedReqs.push(req);
        return {
          ok: true,
          verdict: "request_changes",
          summary: "Found one critical nil guard bug and one style suggestion.",
          providerID: req.providerID,
          modelID: req.modelID,
          durationMs: 1420,
          reviewedFiles: ["internal/worktree/diff_review.go"],
          findings: [
            {
              id: "rf_1",
              severity: "critical",
              file: "internal/worktree/diff_review.go",
              line: 88,
              title: "Missing nil check",
              detail: "client may be nil",
              suggestion: "Guard client == nil",
            },
            {
              id: "rf_2",
              severity: "warning",
              file: "internal/worktree/diff_review.go",
              line: 120,
              title: "Unbounded slice growth",
              detail: "Cap findings count",
            },
            {
              id: "rf_3",
              severity: "suggestion",
              file: "internal/worktree/diff_review.go",
              line: 14,
              title: "Minor naming tweak",
              detail: "Optional rename",
            },
          ],
        };
      };

      const res = await runIndependentDiffReview({
        sessionID: sid,
        scope: "worktree",
        diffs: initialDiffs,
      });
      assertEqual(Boolean(res?.ok), true);
      assertEqual(capturedReqs.length, 1);
      assertEqual(capturedReqs[0].providerID, "openai");
      assertEqual(capturedReqs[0].modelID, "gpt-5.4");
      assertEqual(diffReviewCriticalCount(sid), 1);
      assertDeepEqual(diffReviewState(sid)?.selectedIDs, ["rf_1", "rf_2"]);
      assertEqual(isDiffReviewStale(sid, initialDiffs), false);

      // Modifying a diff stamp marks the previous review stale.
      const changedDiffs: SnapshotFileDiff[] = [
        { ...initialDiffs[0], additions: 22, stamp: "v2" },
      ];
      assertEqual(isDiffReviewStale(sid, changedDiffs), true);

      // Toggle off rf_2, then promote selected findings into reviewCommentsBySession (deduplicated).
      toggleDiffReviewFinding(sid, "rf_2");
      const firstAdded = applySelectedReviewFindingsAsComments(sid);
      const secondAdded = applySelectedReviewFindingsAsComments(sid);
      assertEqual(firstAdded, 1);
      assertEqual(secondAdded, 0);
      const comments = workspace.reviewCommentsBySession[sid] ?? [];
      assertEqual(comments.length, 1);
      assertEqual(comments[0].file, "internal/worktree/diff_review.go");
      assertEqual(comments[0].line, 88);
      assertEqual(comments[0].body.includes("[CRITICAL] Missing nil check"), true);

      const fixPrompt = buildDiffReviewFixPrompt(
        [res!.findings![0]],
        "openai/gpt-5.4"
      );
      assertEqual(fixPrompt.includes("internal/worktree/diff_review.go:88"), true);
      assertEqual(fixPrompt.includes("Guard client == nil"), true);
    } finally {
      Object.assign(hoxiAPI, originalAPI);
      forgetSessionDiffReview(sid);
      setWorkspace(reconcile(saved));
    }
  });

  it("tracks worktree verify freshness and cleans up review + verify stores on session removal", () => {
    const saved = structuredClone(unwrap(workspace));
    const sid = `ses_review_cleanup_${++nextID}`;
    try {
      seedProviders(sid);
      setWorktreeVerifyState(sid, {
        sessionID: sid,
        directory: "/review-test",
        setupStatus: "none",
        runStatus: "succeeded",
        testCommand: "go test ./...",
        lastTestStatus: "succeeded",
        testStale: false,
      });
      assertEqual(isWorktreeTestFreshPass(worktreeVerifyState(sid)), true);

      setWorktreeVerifyState(sid, {
        ...worktreeVerifyState(sid)!,
        testStale: true,
      });
      assertEqual(isWorktreeTestFreshPass(worktreeVerifyState(sid)), false);

      setSelectedDiffReviewModel(sid, "openai/gpt-5.4");
      removeSessionsFromStore([sid]);
      assertEqual(worktreeVerifyState(sid), undefined);
      assertEqual(diffReviewState(sid), undefined);
    } finally {
      forgetSessionDiffReview(sid);
      forgetWorktreeVerifyState(sid);
      setWorkspace(reconcile(saved));
    }
  });

  it("shares verification only within the current directory, diff revision and lifetime", async () => {
    const original = hoxiAPI.getWorktreeVerifyStatus;
    const sid = `ses_verify_reads_${++nextID}`;
    const requests: Array<() => void> = [];
    try {
      hoxiAPI.getWorktreeVerifyStatus = (sessionID, directory) => new Promise((resolve) => {
        const runStatus = `result-${requests.length}`;
        requests.push(() => resolve({ sessionID, directory: directory!, runStatus, setupStatus: "none" }));
      });
      const first = fetchWorktreeVerifyState(sid, "/one");
      assertEqual(fetchWorktreeVerifyState(sid, "/one"), first);
      const second = fetchWorktreeVerifyState(sid, "/two");
      const changed = fetchWorktreeVerifyState(sid, "/two", { diffSignature: "new" });
      assertEqual(fetchWorktreeVerifyState(sid, "/two", { diffSignature: "new" }), changed);
      assertEqual(requests.length, 3);
      requests[1]();
      await second;
      assertEqual(fetchWorktreeVerifyState(sid, "/two"), changed);
      forgetWorktreeVerifyState(sid);
      const fresh = fetchWorktreeVerifyState(sid, "/two");
      assertEqual(requests.length, 4);
      requests[3]();
      await fresh;
      requests[0](); requests[2]();
      await Promise.all([first, changed]);
      assertEqual(worktreeVerifyState(sid)?.runStatus, "result-3");
      hoxiAPI.getWorktreeVerifyStatus = async () => { throw new Error("offline"); };
      const failure = fetchWorktreeVerifyState(sid, "/two");
      await failure.catch(() => {});
      const retry = fetchWorktreeVerifyState(sid, "/two");
      await retry.catch(() => {});
      assertEqual(failure === retry, false);
    } finally {
      hoxiAPI.getWorktreeVerifyStatus = original;
      forgetWorktreeVerifyState(sid);
    }
  });

  it("replaces omitted fields and isolates late __root__ mutations after switching workspaces", async () => {
    const saved = { ...hoxiAPI };
    const sid = "__root__";
    const previous = worktreeVerifyState(sid);
    const snapshot = { sessionID: sid, setupStatus: "none", runStatus: "idle", directory: "/one" };
    let finish!: () => void;
    try {
      setWorktreeVerifyState(sid, { ...snapshot, runCommand: "run-one", testStale: true });
      assertEqual(worktreeVerifyState(sid, "/two"), undefined);
      hoxiAPI.runWorktreeVerify = () => new Promise((resolve) => {
        finish = () => resolve({ ...snapshot, runStatus: "running", runCommand: "run-one" });
      });
      const mutation = startWorktreeVerify({ sessionID: sid, directory: "/one", kind: "run" });
      hoxiAPI.getWorktreeVerifyStatus = async () => ({ ...snapshot, directory: "/two" });
      await fetchWorktreeVerifyState(sid, "/two");
      finish();
      await mutation;
      const state = worktreeVerifyState(sid, "/two");
      assertEqual(state?.runStatus, "idle");
      assertEqual(state?.runCommand, undefined);
      assertEqual(state?.testStale, undefined);
    } finally {
      Object.assign(hoxiAPI, saved);
      forgetWorktreeVerifyState(sid);
      if (previous) setWorktreeVerifyState(sid, previous);
    }
  });

  it("uses a single poll timer per live verification scope and releases the last subscription", () => {
    const g = globalThis as Record<string, unknown>;
    const saved = [g.setInterval, g.clearInterval];
    const active = new Set<number>();
    let id = 0;
    g.setInterval = () => { active.add(++id); return id; };
    g.clearInterval = (timer: number) => active.delete(timer);
    const stopA = watchWorktreeVerify("__root__", "/one");
    const stopB = watchWorktreeVerify("__root__", "/one");
    const stopC = watchWorktreeVerify("__root__", "/two");
    try {
      assertEqual(active.size, 2);
      stopA(); stopA();
      assertEqual(active.size, 2);
      stopB(); stopC();
      assertEqual(active.size, 0);
    } finally {
      stopA(); stopB(); stopC();
      [g.setInterval, g.clearInterval] = saved;
    }
  });

  it("ignores stale out-of-order verify poll responses after a newer stop response", async () => {
    const saved = structuredClone(unwrap(workspace));
    const originalAPI = { ...hoxiAPI };
    const sid = `ses_verify_race_${++nextID}`;
    let resolveSlowPoll!: (value: any) => void;
    try {
      seedProviders(sid);
      hoxiAPI.getWorktreeVerifyStatus = () =>
        new Promise((resolve) => {
          resolveSlowPoll = resolve;
        });
      hoxiAPI.stopWorktreeVerify = async () => ({
        sessionID: sid,
        directory: "/review-test",
        setupStatus: "none",
        runStatus: "stopped",
        lastTestStatus: "stopped",
      });

      const slowPoll = fetchWorktreeVerifyState(sid, "/review-test");
      await stopWorktreeVerifyRun(sid, "/review-test");
      assertEqual(worktreeVerifyState(sid)?.runStatus, "stopped");

      resolveSlowPoll({
        sessionID: sid,
        directory: "/review-test",
        setupStatus: "none",
        runStatus: "running",
        lastTestStatus: "running",
      });
      await slowPoll;
      assertEqual(worktreeVerifyState(sid)?.runStatus, "stopped");

      // A passive poll started during an in-flight start mutation must neither
      // overwrite during the mutation nor clobber the mutation result after it finishes.
      let resolveStart!: (value: any) => void;
      let resolveOverlappingPoll!: (value: any) => void;
      hoxiAPI.runWorktreeVerify = () =>
        new Promise((resolve) => {
          resolveStart = resolve;
        });
      hoxiAPI.getWorktreeVerifyStatus = () =>
        new Promise((resolve) => {
          resolveOverlappingPoll = resolve;
        });
      const startPromise = startWorktreeVerify({
        sessionID: sid,
        directory: "/review-test",
        kind: "test",
      });
      const overlappingPoll = fetchWorktreeVerifyState(sid, "/review-test");
      resolveStart({
        sessionID: sid,
        directory: "/review-test",
        setupStatus: "none",
        activeKind: "test",
        runStatus: "running",
        lastTestStatus: "running",
      });
      await startPromise;
      assertEqual(worktreeVerifyState(sid)?.runStatus, "running");

      resolveOverlappingPoll({
        sessionID: sid,
        directory: "/review-test",
        setupStatus: "none",
        runStatus: "idle",
        lastTestStatus: "stopped",
      });
      await overlappingPoll;
      assertEqual(worktreeVerifyState(sid)?.runStatus, "running");
    } finally {
      Object.assign(hoxiAPI, originalAPI);
      forgetSessionDiffReview(sid);
      forgetWorktreeVerifyState(sid);
      setWorkspace(reconcile(saved));
    }
  });

  it("tracks selective file staging, forwards selected files to commit/review, and collects recall dirs", async () => {
    const saved = structuredClone(unwrap(workspace));
    const originalAPI = { ...hoxiAPI };
    const sid = `ses_selective_${++nextID}`;
    const diffs: SnapshotFileDiff[] = [
      { file: "a.go", status: "modified", additions: 4, deletions: 1 },
      { file: "b.go", status: "modified", additions: 2, deletions: 0 },
      { file: "sub/c.go", status: "added", additions: 10, deletions: 0 },
    ];
    const commitCalls: Array<{ files?: string[] }> = [];
    const reviewCalls: WorktreeDiffReviewRequest[] = [];
    try {
      seedProviders(sid);
      setWorkspace({
        rootDir: "/ws-main",
        savedWorkspaces: [
          {
            id: "ws_main",
            name: "Main",
            color: "#3b82f6",
            folders: [{ id: "f1", path: "/ws-main", isPrimary: true, position: 0 }],
            createdAt: "2026-12-01T00:00:00Z",
            updatedAt: "2026-12-01T00:00:00Z",
          },
          {
            id: "ws_other",
            name: "Agent",
            color: "#10b981",
            folders: [{ id: "f2", path: "/ws-agent", isPrimary: true, position: 0 }],
            createdAt: "2026-12-01T00:00:00Z",
            updatedAt: "2026-12-01T00:00:00Z",
          },
          {
            id: "ws_archived",
            name: "Old",
            color: "#6b7280",
            archived: true,
            folders: [{ id: "f3", path: "/ws-old", isPrimary: true, position: 0 }],
            createdAt: "2026-12-01T00:00:00Z",
            updatedAt: "2026-12-01T00:00:00Z",
          },
        ],
      });

      assertEqual(hasPartialDiffSelection(sid, diffs), false);
      toggleDiffFileSelected(sid, "b.go");
      assertEqual(isDiffFileSelected(sid, "b.go"), false);
      assertEqual(hasPartialDiffSelection(sid, diffs), true);
      assertDeepEqual(
        filterSelectedDiffs(sid, diffs).map((d) => d.file),
        ["a.go", "sub/c.go"]
      );

      hoxiAPI.reviewWorktreeDiff = async (req) => {
        reviewCalls.push(req);
        return { ok: true, verdict: "approve", summary: "Clean", findings: [] };
      };
      await runIndependentDiffReview({
        sessionID: sid,
        scope: "worktree",
        diffs: filterSelectedDiffs(sid, diffs),
        selectedFiles: ["a.go", "sub/c.go"],
      });
      assertDeepEqual(reviewCalls[0]?.files, ["a.go", "sub/c.go"]);

      hoxiAPI.commitWorktree = async (_s, _m, opts) => {
        commitCalls.push({ files: opts?.files });
        return { ok: true, commit: "abc1234", pushed: false };
      };
      hoxiAPI.getWorktreeStatus = async () => ({
        sessionID: sid,
        isolated: false,
        directory: "/ws-main",
        dirty: true,
        changedFiles: 1,
        uncommittedLines: 2,
        additions: 2,
        deletions: 0,
      });
      hoxiAPI.getWorktreeDiff = async () => [diffs[1]];
      hoxiAPI.getMessages = async () => [];

      await commitWorktreeChanges("feat: partial commit", { files: ["a.go", "sub/c.go"] });
      assertDeepEqual(commitCalls[0]?.files, ["a.go", "sub/c.go"]);

      toggleDiffFilesBatch(sid, ["a.go", "b.go", "sub/c.go"], true);
      assertEqual(hasPartialDiffSelection(sid, diffs), false);
      clearDiffFileSelection(sid);

      const recallDirs = collectRecallSearchDirectories();
      assertEqual(recallDirs.includes("/ws-main"), true);
      assertEqual(recallDirs.includes("/ws-agent"), true);
      assertEqual(recallDirs.includes("/ws-old"), false);
    } finally {
      Object.assign(hoxiAPI, originalAPI);
      forgetSessionDiffReview(sid);
      setWorkspace(reconcile(saved));
    }
  });
});
