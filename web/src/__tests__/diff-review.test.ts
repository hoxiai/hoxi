import { reconcile, unwrap } from "solid-js/store";
import { hoxiAPI, type WorktreeDiffReviewRequest } from "../services/api";
import type { SnapshotFileDiff } from "../services/sse-types";
import {
  applySelectedReviewFindingsAsComments,
  buildDiffReviewFixPrompt,
  diffReviewCriticalCount,
  diffReviewState,
  fetchWorktreeVerifyState,
  forgetSessionDiffReview,
  forgetWorktreeVerifyState,
  isDiffReviewStale,
  isWorktreeTestFreshPass,
  removeSessionsFromStore,
  resolveDiffReviewModel,
  runIndependentDiffReview,
  setSelectedDiffReviewModel,
  setWorktreeVerifyState,
  setWorkspace,
  stopWorktreeVerifyRun,
  toggleDiffReviewFinding,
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
    } finally {
      Object.assign(hoxiAPI, originalAPI);
      forgetSessionDiffReview(sid);
      forgetWorktreeVerifyState(sid);
      setWorkspace(reconcile(saved));
    }
  });
});
