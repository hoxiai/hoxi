// web/src/__tests__/provider-health.test.ts
import {
  approvalToolBadgeLabel,
  deriveHierarchicalRules,
  exactAllowRules,
  extraBackendApprovalCategories,
  extractGlobalPermissionRules,
  extractPermissionDiffs,
  isExactRule,
  isPersistableRule,
  rulesForReply,
} from "../components/approval/approval-helpers";
import {
  countDiffLines,
  extractTargetFile,
  processCarriageReturns,
} from "../components/timeline/tool-card-helpers";
import type { PermissionRequest, ToolPart } from "../services/sse-types";
import { getCandidateBreaker } from "../store/auto-breaker";
import { computeProviderHealth, findBestFallbackModel } from "../store/provider-health";
import {
  emptyStats,
  forgetSessionTelemetry,
  isBalanceError,
  isContextOverflowError,
  isModelUnavailableError,
  pushSample,
  recordAssistantTurnUpdated,
  recordPromptDispatched,
  recordToolPartUpdate,
  recordUserAbortAction,
} from "../store/provider-telemetry";
import { setWorkspace, workspace } from "../store/workspace";
import { assertDeepEqual, assertEqual, assertTrue, describe, it } from "./test-harness";

describe("approval & toolcard pure helpers", () => {
  it("extracts structured diffs and hierarchical command rules from PermissionRequest", () => {
    const req: PermissionRequest = {
      id: "perm_1",
      sessionID: "ses_1",
      permission: "bash",
      patterns: ["git push --force origin main"],
      always: [],
      metadata: {
        filediff: {
          file: "src/main.ts",
          before: "const a = 1;\n",
          after: "const a = 2;\n",
          additions: 1,
          deletions: 1,
        },
      },
    };

    const diffs = extractPermissionDiffs(req);
    assertEqual(diffs.length, 1);
    assertEqual(diffs[0].file, "src/main.ts");
    assertEqual(diffs[0].additions, 1);

    const rules = deriveHierarchicalRules(req, "git push --force origin main");
    assertDeepEqual(rules, ["git push *", "git *"]);
  });

  it("only persists exact permission rules and never wildcard prefixes", () => {
    assertEqual(isExactRule("git status"), true);
    assertEqual(isExactRule("git *"), false);
    assertEqual(isExactRule("src/*.ts"), false);
    assertEqual(isExactRule("  "), false);

    const shell: PermissionRequest = {
      id: "perm_shell",
      sessionID: "ses_1",
      permission: "bash",
      patterns: ["git status"],
      always: ["git *"],
      metadata: {},
    };
    assertDeepEqual(exactAllowRules(shell), { "git status": "allow" });

    // The broad "always" patterns OpenCode suggests must never be persisted,
    // otherwise `git push --force` would skip the approval gate.
    const force: PermissionRequest = {
      ...shell,
      patterns: ["git push --force origin main"],
      always: ["git push *", "git *"],
    };
    assertDeepEqual(exactAllowRules(force), { "git push --force origin main": "allow" });
    const install: PermissionRequest = {
      ...shell,
      patterns: ["npm install lodash"],
      always: ["npm *", "npm install *"],
    };
    assertDeepEqual(exactAllowRules(install), { "npm install lodash": "allow" });
    assertDeepEqual(
      exactAllowRules({ ...shell, patterns: ["git *", "*"] }),
      {},
      "wildcards must not become global allow rules"
    );

    const fileEdit: PermissionRequest = {
      ...shell,
      permission: "edit",
      patterns: ["src/main.ts"],
      always: ["*"],
    };
    assertDeepEqual(
      exactAllowRules(fileEdit),
      {},
      "relative file paths must not leak into the global config"
    );
    assertEqual(isPersistableRule("*", "deny"), false);
    assertEqual(isPersistableRule("git *", "deny"), true);
    assertEqual(isPersistableRule("git *", "allow"), false);
  });

  it("only persists explicitly selected rules, keeping session always strictly session-scoped", () => {
    const req: PermissionRequest = {
      id: "perm_reply",
      sessionID: "ses_1",
      permission: "bash",
      patterns: ["npm install lodash"],
      always: ["npm *"],
      metadata: {},
    };
    assertDeepEqual(rulesForReply(req, "once", false, {}), {});
    assertDeepEqual(
      rulesForReply(req, "always", false, {}),
      {},
      "session-always button must not silently persist global rules"
    );
    assertDeepEqual(
      rulesForReply(req, "always", false, { "npm install lodash": "allow" }),
      { "npm install lodash": "allow" },
      "explicit exact allow rule still persists"
    );
    assertDeepEqual(
      rulesForReply(req, "always", false, { "npm install lodash": "deny" }),
      {},
      "an explicit deny must win over allow"
    );
    assertDeepEqual(
      rulesForReply(req, "reject", false, { "npm install lodash": "allow", "npm *": "deny" }),
      { "npm *": "deny" },
      "only deny picks persist on reject"
    );
    assertDeepEqual(rulesForReply(req, "always", true, {}), {});
    assertDeepEqual(rulesForReply(req, "always", true, { "npm *": "deny" }), {});
    assertDeepEqual(rulesForReply(req, "always", false, {}, { "npm *": "allow" }), {
      "npm *": "allow",
    });

    assertEqual(extraBackendApprovalCategories("secret_read", "env_secrets"), "");
    assertEqual(
      extraBackendApprovalCategories("secret_read", "env_secrets,publish_deploy"),
      "publish_deploy"
    );
    assertEqual(
      approvalToolBadgeLabel({
        id: "per_rnr_1",
        sessionID: "ses_1",
        permission: "tool",
        patterns: ["mcp_call_tool"],
        always: [],
        metadata: { tool: "mcp_call_tool" },
      }),
      "mcp_call_tool"
    );
    assertDeepEqual(
      extractGlobalPermissionRules({
        bash: { "*": "ask", "git status": "allow", "git push *": "deny" },
        edit: "ask",
      }),
      [
        { tool: "bash", pattern: "git push *", decision: "deny" },
        { tool: "bash", pattern: "git status", decision: "allow" },
      ]
    );
  });

  it("processes terminal carriage returns and counts diff lines accurately", () => {
    assertEqual(processCarriageReturns("progress 10%\rprogress 100%\ndone"), "progress 100%\ndone");
    assertDeepEqual(
      countDiffLines("@@ -1,2 +1,2 @@\n-old line\n+new line 1\n+new line 2"),
      { additions: 2, deletions: 1 }
    );
    const toolPart: ToolPart = {
      id: "part_1",
      sessionID: "ses_1",
      messageID: "msg_1",
      type: "tool",
      callID: "call_1",
      tool: "edit",
      state: {
        status: "completed",
        input: { filePath: "/Users/test/app.tsx" },
        output: "",
        title: "Edit app.tsx",
        metadata: {},
        time: { start: 100, end: 200 },
      },
    };
    assertEqual(extractTargetFile(toolPart), "/Users/test/app.tsx");
  });
});

describe("provider telemetry health scoring", () => {
  it("grades untested, healthy, and degraded providers accurately", () => {
    const untested = computeProviderHealth("non_existent_provider");
    assertEqual(untested.status, "untested");
    assertEqual(untested.stabilityScore, null);

    setWorkspace("providerTelemetry", "openai_test", {
      providerID: "openai_test",
      totalTurns: 10,
      successTurns: 10,
      errorTurns: 0,
      timeoutTurns: 0,
      retryCount: 0,
      revertCount: 0,
      hallucinationFlags: 0,
      toolCallsTotal: 8,
      toolCallsFailed: 0,
      cacheHitTurns: 5,
      ttftSamplesMs: [420, 480],
      tpsSamples: [55, 65],
      recentIncidents: [],
      updatedAt: Date.now(),
    });

    const healthy = computeProviderHealth("openai_test");
    assertEqual(healthy.status, "healthy");
    assertEqual(healthy.stabilityScore, 100);
    assertEqual(healthy.avgTtftMs, 450);

    setWorkspace("providerTelemetry", "relay_downgraded", {
      providerID: "relay_downgraded",
      totalTurns: 6,
      successTurns: 6,
      errorTurns: 0,
      timeoutTurns: 0,
      retryCount: 0,
      revertCount: 0,
      hallucinationFlags: 2,
      toolCallsTotal: 6,
      toolCallsFailed: 0,
      cacheHitTurns: 0,
      reasoningTurns: 0,
      ttftSamplesMs: [380, 410],
      tpsSamples: [70, 80],
      recentIncidents: [],
      updatedAt: Date.now(),
    });

    const downgraded = computeProviderHealth("relay_downgraded");
    assertEqual(downgraded.stabilityScore, 100);
    assertTrue(
      downgraded.riskTags.includes("high_hallucination"),
      "expected high_hallucination risk tag when hallucination ratio >= 15%"
    );
    assertEqual(downgraded.status, "degraded");
  });

  it("isolates per-model scores and hides scores for un-run or probe-only models", () => {
    setWorkspace("providerTelemetry", "probe_only_provider", {
      providerID: "probe_only_provider",
      totalTurns: 0,
      successTurns: 0,
      errorTurns: 0,
      timeoutTurns: 0,
      retryCount: 0,
      revertCount: 0,
      hallucinationFlags: 0,
      toolCallsTotal: 0,
      toolCallsFailed: 0,
      cacheHitTurns: 0,
      ttftSamplesMs: [],
      tpsSamples: [],
      lastProbeOk: true,
      lastProbeLatencyMs: 220,
      recentIncidents: [],
      updatedAt: Date.now(),
    });

    const probeOnly = computeProviderHealth("probe_only_provider");
    assertEqual(probeOnly.status, "untested");
    assertEqual(probeOnly.stabilityScore, null);

    setWorkspace("providerTelemetry", "multi_model_provider", {
      providerID: "multi_model_provider",
      totalTurns: 5,
      successTurns: 5,
      errorTurns: 0,
      timeoutTurns: 0,
      retryCount: 0,
      revertCount: 0,
      hallucinationFlags: 0,
      toolCallsTotal: 4,
      toolCallsFailed: 0,
      cacheHitTurns: 2,
      ttftSamplesMs: [350],
      tpsSamples: [60],
      models: {
        "model-scored": {
          modelID: "model-scored",
          totalTurns: 5,
          successTurns: 5,
          errorTurns: 0,
          timeoutTurns: 0,
          retryCount: 0,
          revertCount: 0,
          hallucinationFlags: 0,
          toolCallsTotal: 4,
          toolCallsFailed: 0,
          cacheHitTurns: 2,
          ttftSamplesMs: [350],
          tpsSamples: [60],
          updatedAt: Date.now(),
        },
      },
      recentIncidents: [],
      updatedAt: Date.now(),
    });

    const scoredModel = computeProviderHealth("multi_model_provider", "model-scored");
    assertEqual(scoredModel.status, "healthy");
    assertEqual(scoredModel.stabilityScore, 100);

    const unscoredSiblingModel = computeProviderHealth("multi_model_provider", "model-never-run");
    assertEqual(unscoredSiblingModel.status, "untested");
    assertEqual(unscoredSiblingModel.stabilityScore, null);
  });

  it("grades failure-only providers as degraded with zero stability", () => {
    setWorkspace("providerTelemetry", "failure_only", {
      ...emptyStats("failure_only"), totalTurns: 3, errorTurns: 3,
    });
    const health = computeProviderHealth("failure_only");
    assertEqual(health.stabilityScore, 0);
    assertEqual(health.status, "degraded");
    assertDeepEqual(pushSample([90], 0, true), [90, 0]);
    assertDeepEqual(pushSample([90], 0), [90]);
  });

  it("does not permanently flag high-volume providers when lifetime timeout or hallucination ratio is low", () => {
    setWorkspace("providerTelemetry", "high_volume_subapi", {
      ...emptyStats("high_volume_subapi"),
      totalTurns: 40_000,
      successTurns: 39_920,
      errorTurns: 80,
      timeoutTurns: 6,
      hallucinationFlags: 70,
      toolCallsTotal: 12_000,
      toolCallsFailed: 10,
      ttftSamplesMs: [420, 480],
      tpsSamples: [60, 75],
    });
    const health = computeProviderHealth("high_volume_subapi");
    assertEqual(health.stabilityScore, 100);
    assertDeepEqual(health.riskTags, []);
    assertEqual(health.status, "healthy");
  });

  it("does not flag high_hallucination when tool success rate is healthy and revertCount is zero", () => {
    setWorkspace("providerTelemetry", "agy_agentic", {
      ...emptyStats("agy_agentic"),
      totalTurns: 50,
      successTurns: 49,
      errorTurns: 1,
      revertCount: 0,
      hallucinationFlags: 10,
      toolCallsTotal: 400,
      toolCallsFailed: 8,
    });
    const health = computeProviderHealth("agy_agentic");
    assertEqual(health.stabilityScore, 98);
    assertDeepEqual(health.riskTags, []);
    assertEqual(health.status, "healthy");
  });
});

describe("context overflow detection", () => {
  const info = (error?: { name: string; message?: string; statusCode?: number }) =>
    ({
      id: "msg_1",
      sessionID: "ses_1",
      role: "assistant",
      time: { created: 1 },
      error: error && {
        name: error.name,
        data: { message: error.message, statusCode: error.statusCode },
      },
    } as any);

  it("recognizes context-window failures by error name and by message", () => {
    assertEqual(isContextOverflowError(info({ name: "ContextOverflowError" })), true);
    assertEqual(isContextOverflowError(info({ name: "MessageOutputLengthError" })), true);
    assertEqual(
      isContextOverflowError(
        info({ name: "APIError", message: "This model's maximum context length is 128000 tokens" })
      ),
      true
    );
    assertEqual(
      isContextOverflowError(info({ name: "APIError", message: "prompt is too long: 200001 tokens" })),
      true
    );
    assertEqual(isContextOverflowError(info({ name: "APIError", message: "Insufficient balance" })), false);
    assertEqual(isContextOverflowError(info({ name: "APIError", statusCode: 429 })), false);
    assertEqual(isContextOverflowError(info(undefined)), false);
    assertEqual(isContextOverflowError(null), false);
  });

  it("keeps aborts and watchdog stalls out of the overflow path", () => {
    assertEqual(isContextOverflowError(info({ name: "MessageAbortedError", message: "Aborted" })), false);
    assertEqual(isContextOverflowError(info({ name: "RunnerStalledError" })), false);
  });
});

describe("model unavailable detection", () => {
  const info = (error?: { name: string; message?: string; statusCode?: number }) =>
    ({
      id: "msg_1",
      sessionID: "ses_1",
      role: "assistant",
      time: { created: 1 },
      error: error && {
        name: error.name,
        data: { message: error.message, statusCode: error.statusCode },
      },
    } as any);

  it("recognizes a stale engine model catalog", () => {
    assertEqual(isModelUnavailableError(info({ name: "ProviderModelNotFoundError" })), true);
    assertEqual(
      isModelUnavailableError(
        info({ name: "UnknownError", message: "Model not found: subapi/QoderCN-DeepSeek-Flash." })
      ),
      true
    );
    assertEqual(
      isModelUnavailableError(
        info({ name: "OpenCodeError", message: 'model "subapi/x" is not loaded in the running engine' })
      ),
      true
    );
  });

  it("does not misclassify unrelated failures", () => {
    assertEqual(isModelUnavailableError(info({ name: "APIError", message: "Insufficient balance" })), false);
    assertEqual(isModelUnavailableError(info({ name: "MessageAbortedError", message: "Aborted" })), false);
    assertEqual(isModelUnavailableError(info(undefined)), false);
    assertEqual(isModelUnavailableError(null), false);
  });
});

describe("balance exhausted detection", () => {
  const info = (error?: { name: string; message?: string; statusCode?: number }, providerID = "") =>
    ({
      id: `msg_${Math.random().toString(36).slice(2)}`,
      sessionID: "ses_balance",
      role: "assistant",
      providerID,
      modelID: "",
      time: { created: 1 },
      error: error && {
        name: error.name,
        data: { message: error.message, statusCode: error.statusCode },
      },
    } as any);

  it("recognizes 402 and out-of-balance wording", () => {
    assertEqual(isBalanceError(info({ name: "APIError", message: "Insufficient balance", statusCode: 402 })), true);
    assertEqual(isBalanceError(info({ name: "APIError", statusCode: 402 })), true);
    assertEqual(
      isBalanceError(info({ name: "APIError", message: "You exceeded your current quota", statusCode: 429 })),
      true
    );
    assertEqual(isBalanceError(info({ name: "APIError", message: "\u8d26\u6237\u4f59\u989d\u4e0d\u8db3" })), true);
    assertEqual(isBalanceError(info({ name: "APIError", message: "Your credit balance is too low" })), true);
    assertEqual(
      isBalanceError(
        info({
          name: "RunnerError",
          message: "You've reached your daily usage limit for Chat. Come back tomorrow to continue working with me.",
        })
      ),
      true
    );
  });

  it("does not treat rate limits or other failures as balance", () => {
    assertEqual(isBalanceError(info({ name: "APIError", message: "Too many requests", statusCode: 429 })), false);
    assertEqual(isBalanceError(info({ name: "APIError", message: "Bad gateway", statusCode: 502 })), false);
    assertEqual(isBalanceError(info({ name: "ContextOverflowError" })), false);
    assertEqual(isBalanceError(info(undefined)), false);
    assertEqual(isBalanceError(null), false);
  });

  it("keeps balance failures out of provider stability", () => {
    setWorkspace("providerTelemetry", "balance_test", undefined as any);
    const turn = info({ name: "APIError", message: "Insufficient balance", statusCode: 402 }, "balance_test");
    turn.modelID = "m1";
    recordAssistantTurnUpdated(turn);
    assertEqual(computeProviderHealth("balance_test").status, "untested");
    assertEqual(getCandidateBreaker("balance_test", "m1")?.lastClass, "quota");

    recordAssistantTurnUpdated(info({ name: "APIError", message: "Bad gateway", statusCode: 502 }, "balance_test"));
    assertEqual(computeProviderHealth("balance_test").stabilityScore, 0);
    assertEqual(computeProviderHealth("balance_test").status, "warning", "single transient failure stays warning before burst threshold");
  });

  it("keeps 400 invalid_request_error, context overflow, and content policy out of provider stability and excludes CLI runtimes from HTTP fallbacks", () => {
    setWorkspace("providerTelemetry", "subapi_sig_test", undefined as any);
    const sigErr = info(
      {
        name: "NativeAgentError",
        message:
          'HTTP 400: {"type":"error","error":{"type":"invalid_request_error","message":"messages.1.content.0: Invalid \'signature\' in \'thinking\' block"}}',
        statusCode: 400,
      },
      "subapi_sig_test"
    );
    sigErr.modelID = "antigravity-claude-opus-5-5-high";
    sigErr.error.data.kind = "badRequest";
    recordAssistantTurnUpdated(sigErr);
    recordAssistantTurnUpdated(
      info({ name: "ContextOverflowError", message: "prompt is too long", statusCode: 400 }, "subapi_sig_test")
    );
    recordAssistantTurnUpdated(
      info({ name: "APIError", message: "blocked by content policy", statusCode: 400 }, "subapi_sig_test")
    );
    assertEqual(computeProviderHealth("subapi_sig_test").status, "untested");
    assertEqual(computeProviderHealth("subapi_sig_test").stabilityScore, null);

    setWorkspace("providers", [
      { id: "subapi", name: "SubAPI", models: { "claude-opus": { id: "claude-opus", name: "Claude Opus" } } },
      { id: "qoder", name: "Qoder CLI", source: "runner", models: { Auto: { id: "Auto", name: "Auto" } } },
      { id: "openai", name: "OpenAI", models: { "gpt-5": { id: "gpt-5", name: "GPT-5" } } },
    ] as any);
    setWorkspace("connectedProviders", ["subapi", "qoder", "openai"]);
    setWorkspace("defaultModels", { subapi: "claude-opus", qoder: "Auto", openai: "gpt-5" });
    const httpFallback = findBestFallbackModel("subapi", { httpOnly: true });
    assertDeepEqual(httpFallback, { providerID: "openai", modelID: "gpt-5" });
  });

  it("clears active turn telemetry on turn completion and session purge so late aborts do not penalize prior turns", () => {
    const origNow = Date.now;
    let fakeNow = 1_000_000;
    Date.now = () => fakeNow;
    try {
      setWorkspace("providerTelemetry", "abort_guard_prov", undefined as any);
      recordPromptDispatched("ses_abort_guard", "abort_guard_prov", "m-fast");
      fakeNow += 1_000;
      recordAssistantTurnUpdated({
        id: "msg_done_1",
        sessionID: "ses_abort_guard",
        role: "assistant",
        providerID: "abort_guard_prov",
        modelID: "m-fast",
        time: { created: 1_000_000, completed: 1_001_000 },
      } as any);

      // 30s later, an abort on the now-settled session must NOT charge a timeout against the completed turn.
      fakeNow += 30_000;
      recordUserAbortAction("ses_abort_guard");
      assertEqual(workspace.providerTelemetry["abort_guard_prov"]?.timeoutTurns ?? 0, 0);
      assertEqual(workspace.providerTelemetry["abort_guard_prov"]?.recentIncidents?.length ?? 0, 0);

      // Session purge also clears an active uncompleted dispatch before abort.
      recordPromptDispatched("ses_purged", "abort_guard_prov", "m-fast");
      fakeNow += 20_000;
      forgetSessionTelemetry(["ses_purged"]);
      recordUserAbortAction("ses_purged");
      assertEqual(workspace.providerTelemetry["abort_guard_prov"]?.timeoutTurns ?? 0, 0);
      assertEqual(workspace.providerTelemetry["abort_guard_prov"]?.recentIncidents?.length ?? 0, 0);
    } finally {
      Date.now = origNow;
    }
  });
});

describe("tool telemetry dedup, non-model failure filtering, and instability threshold", () => {
  const mkToolPart = (
    sessionID: string,
    messageID: string,
    id: string,
    tool: string,
    status: "completed" | "error",
    opts?: { error?: string; metadata?: Record<string, any> }
  ): ToolPart => ({
    id,
    sessionID,
    messageID,
    type: "tool",
    callID: `call_${messageID}_${id}`,
    tool,
    state:
      status === "completed"
        ? {
            status: "completed",
            input: {},
            output: "ok",
            title: tool,
            metadata: opts?.metadata ?? {},
            time: { start: 100, end: 200 },
          }
        : {
            status: "error",
            input: {},
            error: opts?.error ?? "tool failed",
            metadata: opts?.metadata,
            time: { start: 100, end: 200 },
          },
  });

  it("scopes tool dedup keys by session and message so reused part IDs are counted and cleaned up", () => {
    const prov = "neon_dedup_prov";
    setWorkspace("providerTelemetry", prov, undefined as any);
    recordPromptDispatched("ses_dedup_1", prov, "gemini-4-neon");

    // Same raw engine-local part ID `tool_1` across two turns in the same session, and across a second session.
    recordToolPartUpdate(mkToolPart("ses_dedup_1", "msg_a1", "tool_1", "read", "completed"));
    // Duplicate SSE replay of the exact same (session, message, part, status) must be ignored.
    recordToolPartUpdate(mkToolPart("ses_dedup_1", "msg_a1", "tool_1", "read", "completed"));
    recordToolPartUpdate(mkToolPart("ses_dedup_1", "msg_a2", "tool_1", "read", "completed"));

    recordPromptDispatched("ses_dedup_2", prov, "gemini-4-neon");
    recordToolPartUpdate(mkToolPart("ses_dedup_2", "msg_b1", "tool_1", "read", "completed"));

    const stats = workspace.providerTelemetry[prov]?.models?.["gemini-4-neon"];
    assertEqual(stats?.toolCallsTotal ?? 0, 3, "reused tool_1 across turns/sessions must each be counted once");
    assertEqual(stats?.toolCallsFailed ?? 0, 0);

    // Purging ses_dedup_2 removes its processed tool keys cleanly.
    forgetSessionTelemetry(["ses_dedup_2"]);
    recordPromptDispatched("ses_dedup_2", prov, "gemini-4-neon");
    recordToolPartUpdate(mkToolPart("ses_dedup_2", "msg_b1", "tool_1", "read", "completed"));
    assertEqual(workspace.providerTelemetry[prov]?.models?.["gemini-4-neon"]?.toolCallsTotal ?? 0, 4);
    forgetSessionTelemetry(["ses_dedup_1", "ses_dedup_2"]);
  });

  it("excludes shell exit codes, approval rejections, and cancellations while counting real tool errors", () => {
    const prov = "neon_filter_prov";
    setWorkspace("providerTelemetry", prov, undefined as any);
    recordPromptDispatched("ses_filter_1", prov, "gemini-4-neon");

    // Non-model failures: must be ignored completely (neither total nor failed increments).
    recordToolPartUpdate(
      mkToolPart("ses_filter_1", "msg_1", "prt_1", "bash", "error", { error: "go test failed\n(exit code 1)" })
    );
    recordToolPartUpdate(
      mkToolPart("ses_filter_1", "msg_1", "prt_2", "bash", "error", { error: "exit code 2" })
    );
    recordToolPartUpdate(
      mkToolPart("ses_filter_1", "msg_1", "prt_3", "bash", "error", {
        error: "background command exited with code 1",
      })
    );
    recordToolPartUpdate(
      mkToolPart("ses_filter_1", "msg_1", "prt_4", "bash", "error", {
        error: "The user rejected the bash call in Hoxi",
      })
    );
    recordToolPartUpdate(
      mkToolPart("ses_filter_1", "msg_1", "prt_5", "read", "error", {
        error: "Read-only tool execution was cancelled.",
        metadata: { outcome: "cancelled" },
      })
    );
    recordToolPartUpdate(
      mkToolPart("ses_filter_1", "msg_1", "prt_6", "edit", "error", {
        error: "[outcome_unknown] Tool execution was interrupted while running",
        metadata: { outcome: "outcome_unknown" },
      })
    );
    recordToolPartUpdate(
      mkToolPart("ses_filter_1", "msg_1", "prt_6b", "bash", "error", {
        error: "truncated test log without trailing exit text",
        metadata: { exitCode: 1 },
      })
    );
    recordToolPartUpdate(
      mkToolPart("ses_filter_1", "msg_1", "prt_6c", "bash", "error", {
        error: "Error: Allow Bash to run: git status?",
      })
    );
    recordToolPartUpdate(
      mkToolPart("ses_filter_1", "msg_1", "prt_6d", "bash", "error", {
        error: "tool call denied by pre-tool hook: blocked",
      })
    );

    // Real model tool errors: MUST be counted.
    recordToolPartUpdate(
      mkToolPart("ses_filter_1", "msg_1", "prt_7", "bash", "error", { error: "command is required" })
    );
    recordToolPartUpdate(
      mkToolPart("ses_filter_1", "msg_1", "prt_8", "edit", "error", { error: "oldString not found in file" })
    );
    recordToolPartUpdate(mkToolPart("ses_filter_1", "msg_1", "prt_9", "read", "completed"));

    const stats = workspace.providerTelemetry[prov]?.models?.["gemini-4-neon"];
    assertEqual(stats?.toolCallsTotal ?? 0, 3);
    assertEqual(stats?.toolCallsFailed ?? 0, 2);
    forgetSessionTelemetry(["ses_filter_1"]);
  });

  it("requires minimum failure volume before flagging tool_instability", () => {
    // 1 failure out of 3 calls (67%): should NOT flag tool_instability.
    setWorkspace("providerTelemetry", "neon_low_sample", {
      ...emptyStats("neon_low_sample"),
      totalTurns: 2,
      successTurns: 2,
      toolCallsTotal: 3,
      toolCallsFailed: 1,
    });
    assertEqual(
      computeProviderHealth("neon_low_sample").riskTags.includes("tool_instability"),
      false,
      "single failure on 3 tool calls must not trigger tool_instability"
    );

    // 2 failures out of 5 calls (60%): MUST flag tool_instability.
    setWorkspace("providerTelemetry", "neon_five_two", {
      ...emptyStats("neon_five_two"),
      totalTurns: 2,
      successTurns: 2,
      toolCallsTotal: 5,
      toolCallsFailed: 2,
    });
    assertEqual(computeProviderHealth("neon_five_two").riskTags.includes("tool_instability"), true);

    // 3 failures out of 4 calls (25%): MUST flag tool_instability.
    setWorkspace("providerTelemetry", "neon_four_three", {
      ...emptyStats("neon_four_three"),
      totalTurns: 2,
      successTurns: 2,
      toolCallsTotal: 4,
      toolCallsFailed: 3,
    });
    assertEqual(computeProviderHealth("neon_four_three").riskTags.includes("tool_instability"), true);
  });
});
