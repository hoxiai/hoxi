// web/src/__tests__/orchestration-scope.test.ts
import {
  applyStreamFrameBatch,
  autoStartLiveTurnConvoyPlans,
  bindInlineConvoyPlan,
  buildConvoyCompletionSummaryPrompt,
  buildConvoyConflictResolutionPrompt,
  buildConvoyTaskSpecs,
  clearBoundInlineConvoyPlan,
  clearSessionInterrupted,
  clearSessionLiveStreamedMessages,
  doesConvoyPlanMatchSubtaskPlan,
  extractVisibleAssistantText,
  getBoundInlineConvoyPlanID,
  hasContradictingExplicitSubtaskScope,
  httpErrorStatus,
  indexSession,
  isInlineConvoyCreating,
  isLiveAssistantTurnCompletedNormally,
  isLiveAssistantTurnInProgress,
  isLiveAssistantTurnSettledAbnormally,
  isLiveStreamedAssistantMessage,
  isSubtaskPlanCodeBlockLang,
  markLiveStreamedAssistantMessage,
  markSessionInterrupted,
  mayContainSubtaskPlanCodeBlock,
  normalizeComparablePlansForRecovery,
  normalizeScopePathForCompare,
  parseSubtaskPlanBlock,
  resolveInlineConvoyDirectory,
  restoreInlineConvoyPlan,
  setWorkspace,
  startInlineConvoyPlan,
  upsertMessagePart,
  workspace,
} from "../store/workspace";
import { assertDeepEqual, assertEqual, assertTrue, describe, it } from "./test-harness";

describe("convoy scope normalization, dependency validation, and live assistant text tracking", () => {
  it("normalizes equivalent relative and absolute scope paths relative to plan directory", () => {
    assertEqual(normalizeScopePathForCompare("./client/", "/repo"), "client");
    assertEqual(normalizeScopePathForCompare("client//sub/../README.md", "/repo"), "client/README.md");
    assertEqual(normalizeScopePathForCompare("/repo/client/", "/repo"), "client");
    assertEqual(normalizeScopePathForCompare("/repo/./client/src", "/repo"), "client/src");
    assertEqual(normalizeScopePathForCompare("C:\\Repo\\Client\\", "C:\\Repo"), "Client");
    assertEqual(normalizeScopePathForCompare("c:/repo/client/app.ts", "C:\\Repo"), "client/app.ts");
    assertEqual(normalizeScopePathForCompare("./", "/repo"), ".");

    const serverPlan = {
      title: "Client update",
      directory: "/repo",
      parentSessionID: "ses_norm",
      tasks: [
        {
          id: "task-1",
          prompt: "Update client",
          directory: "client",
          targetPaths: ["client/README.md"],
        },
      ],
    };
    const legacyCard = {
      title: "Client update",
      tasks: [
        {
          id: "task-1",
          prompt: "Update client",
          directory: "./client/",
          targetPaths: ["./client/README.md", "/repo/client/README.md"],
        },
      ],
    };
    assertEqual(
      hasContradictingExplicitSubtaskScope(serverPlan, legacyCard, "/repo"),
      false,
      "equivalent ./client/ and client paths must not be treated as scope conflict"
    );
    assertTrue(
      doesConvoyPlanMatchSubtaskPlan(serverPlan, legacyCard, "ses_norm", "/repo"),
      "equivalent ./client/ and client paths must match during legacy recovery"
    );
  });

  it("rejects self-dependencies, unknown dependencies, and dependency cycles explicitly", () => {
    assertDeepEqual(
      buildConvoyTaskSpecs([
        {
          id: "abc",
          title: "Self",
          prompt: "Do work",
          agent: "",
          depends: "abc",
          directory: "",
          targetPaths: [],
        },
      ]),
      { error: "self-dependency", taskID: "abc" }
    );
    assertDeepEqual(
      buildConvoyTaskSpecs([
        {
          id: "a",
          title: "Missing dep",
          prompt: "Do work",
          agent: "",
          depends: "ghost",
          directory: "",
          targetPaths: [],
        },
      ]),
      { error: "unknown-dependency", taskID: "a", depID: "ghost" }
    );
    assertDeepEqual(
      buildConvoyTaskSpecs([
        { id: "a", title: "", prompt: "A", agent: "", depends: "b", directory: "", targetPaths: [] },
        { id: "b", title: "", prompt: "B", agent: "", depends: "a", directory: "", targetPaths: [] },
      ]),
      { error: "dependency-cycle" }
    );
    assertDeepEqual(
      buildConvoyTaskSpecs([
        { id: "a", title: "", prompt: "A", agent: "", depends: "", directory: "", targetPaths: [] },
        { id: "b", title: "", prompt: "B", agent: "", depends: "a, a", directory: "", targetPaths: [] },
      ]),
      {
        specs: [
          { id: "a", prompt: "A" },
          { id: "b", prompt: "B", dependsOn: ["a"] },
        ],
      }
    );
  });

  it("marks only live-streamed official assistant text parts, never reasoning-only parts", () => {
    const sid = "ses_stream_reasoning_only";
    clearSessionLiveStreamedMessages(sid);
    setWorkspace("messagesBySession", sid, []);
    try {
      applyStreamFrameBatch({
        infos: [{ id: "msg_think", sessionID: sid, role: "assistant", time: { created: 1 } }],
        parts: [{ id: "prt_think", sessionID: sid, messageID: "msg_think", type: "reasoning", text: "thinking", time: { start: 1 } }],
        deltas: [{ sessionID: sid, messageID: "msg_think", partID: "prt_think", field: "text", delta: " more" }],
      });
      assertEqual(
        isLiveStreamedAssistantMessage(sid, "msg_think"),
        false,
        "reasoning-only turns must never mark an assistant message as autoStart-eligible"
      );

      upsertMessagePart({
        id: "prt_reply",
        sessionID: sid,
        messageID: "msg_reply",
        type: "text",
        text: "Final answer",
      });
      assertEqual(
        isLiveStreamedAssistantMessage(sid, "msg_reply"),
        true,
        "official assistant text parts mark the message as live-streamed"
      );
    } finally {
      clearSessionLiveStreamedMessages(sid);
    }
  });

  it("requires normal turn completion for autoStart and revokes eligibility on stop or error", () => {
    const sid = "ses_turn_completion_gate";
    clearSessionInterrupted(sid);
    clearSessionLiveStreamedMessages(sid);
    setWorkspace("statusBySession", sid, { type: "busy" });
    setWorkspace("messagesBySession", sid, [
      {
        info: { id: "msg_a1", sessionID: sid, role: "assistant", time: { created: 100 } },
        parts: [{ id: "prt_1", sessionID: sid, messageID: "msg_a1", type: "text", text: "plan" }],
      },
    ]);
    try {
      markLiveStreamedAssistantMessage(sid, "msg_a1");
      assertEqual(isLiveAssistantTurnCompletedNormally(sid, "msg_a1"), false, "busy turn is not completed");

      // Idle without completed timestamp must still return false
      setWorkspace("statusBySession", sid, { type: "idle" });
      assertEqual(isLiveAssistantTurnCompletedNormally(sid, "msg_a1"), false, "turn without time.completed is rejected");

      // Normal completion returns true for explicit normal terminal finishes (stop / end_turn)
      setWorkspace("messagesBySession", sid, [
        {
          info: { id: "msg_a1", sessionID: sid, role: "assistant", finish: "stop", time: { created: 100, completed: 200 } },
          parts: [{ id: "prt_1", sessionID: sid, messageID: "msg_a1", type: "text", text: "plan" }],
        },
      ]);
      assertEqual(isLiveAssistantTurnCompletedNormally(sid, "msg_a1"), true, "normally completed live turn is eligible");

      setWorkspace("messagesBySession", sid, [
        {
          info: { id: "msg_a1", sessionID: sid, role: "assistant", finish: "end_turn", time: { created: 100, completed: 200 } },
          parts: [{ id: "prt_1", sessionID: sid, messageID: "msg_a1", type: "text", text: "plan" }],
        },
      ]);
      assertEqual(isLiveAssistantTurnCompletedNormally(sid, "msg_a1"), true, "end_turn is eligible");

      // Multi-step turn ending in stop is eligible, while dangling tool-calls is rejected
      setWorkspace("messagesBySession", sid, [
        {
          info: { id: "msg_a1", sessionID: sid, role: "assistant", finish: "tool-calls", time: { created: 100, completed: 150 } },
          parts: [{ id: "prt_1", sessionID: sid, messageID: "msg_a1", type: "text", text: "plan" }],
        },
        {
          info: { id: "msg_a2", sessionID: sid, role: "assistant", finish: "stop", time: { created: 160, completed: 200 } },
          parts: [{ id: "prt_2", sessionID: sid, messageID: "msg_a2", type: "text", text: "done" }],
        },
      ]);
      assertEqual(isLiveAssistantTurnCompletedNormally(sid, "msg_a1"), true, "multi-step turn ending in stop is eligible");

      setWorkspace("messagesBySession", sid, [
        {
          info: { id: "msg_a1", sessionID: sid, role: "assistant", finish: "tool-calls", time: { created: 100, completed: 200 } },
          parts: [{ id: "prt_1", sessionID: sid, messageID: "msg_a1", type: "text", text: "plan" }],
        },
      ]);
      assertEqual(isLiveAssistantTurnCompletedNormally(sid, "msg_a1"), false, "terminal tool-calls finish is rejected");

      // Truncated (length), content_filter, missing finish, aborted, or error turns are rejected
      for (const badFinish of ["length", "content_filter", "", "aborted"]) {
        setWorkspace("messagesBySession", sid, [
          {
            info: {
              id: "msg_a1",
              sessionID: sid,
              role: "assistant",
              ...(badFinish ? { finish: badFinish } : {}),
              time: { created: 100, completed: 200 },
            },
            parts: [{ id: "prt_1", sessionID: sid, messageID: "msg_a1", type: "text", text: "plan" }],
          },
        ]);
        assertEqual(
          isLiveAssistantTurnCompletedNormally(sid, "msg_a1"),
          false,
          `finish="${badFinish}" must not pass normal completion gate`
        );
        assertEqual(
          isLiveAssistantTurnSettledAbnormally(sid, "msg_a1"),
          true,
          `finish="${badFinish}" is classified as settled abnormally`
        );
      }

      // A past turn followed by a subsequent user turn must NEVER return eligible
      setWorkspace("messagesBySession", sid, [
        {
          info: { id: "msg_u1", sessionID: sid, role: "user", time: { created: 90 } },
          parts: [],
        },
        {
          info: { id: "msg_a1", sessionID: sid, role: "assistant", finish: "stop", time: { created: 100, completed: 200 } },
          parts: [{ id: "prt_1", sessionID: sid, messageID: "msg_a1", type: "text", text: "plan" }],
        },
        {
          info: { id: "msg_u2", sessionID: sid, role: "user", time: { created: 300 } },
          parts: [],
        },
        {
          info: { id: "msg_a2", sessionID: sid, role: "assistant", finish: "stop", time: { created: 310, completed: 400 } },
          parts: [{ id: "prt_2", sessionID: sid, messageID: "msg_a2", type: "text", text: "later reply" }],
        },
      ]);
      assertEqual(
        isLiveAssistantTurnCompletedNormally(sid, "msg_a1"),
        false,
        "past turn superseded by a subsequent user message must never autoStart"
      );
      assertEqual(
        isLiveAssistantTurnInProgress(sid, "msg_a1"),
        false,
        "past turn superseded by a subsequent user message is not in progress"
      );
      assertEqual(
        isLiveAssistantTurnSettledAbnormally(sid, "msg_a1"),
        true,
        "past turn superseded by a subsequent user message can be retired"
      );

      setWorkspace("messagesBySession", sid, [
        {
          info: {
            id: "msg_a1",
            sessionID: sid,
            role: "assistant",
            finish: "error",
            error: { name: "APIError", data: { message: "boom" } },
            time: { created: 100, completed: 200 },
          },
          parts: [{ id: "prt_1", sessionID: sid, messageID: "msg_a1", type: "text", text: "plan" }],
        },
      ]);
      assertEqual(isLiveAssistantTurnCompletedNormally(sid, "msg_a1"), false, "errored turn is rejected");

      // markSessionInterrupted clears live-streamed flags and blocks late re-marking
      setWorkspace("messagesBySession", sid, [
        {
          info: { id: "msg_a1", sessionID: sid, role: "assistant", finish: "stop", time: { created: 100, completed: 200 } },
          parts: [{ id: "prt_1", sessionID: sid, messageID: "msg_a1", type: "text", text: "plan" }],
        },
      ]);
      markSessionInterrupted(sid, "stopped");
      assertEqual(isLiveStreamedAssistantMessage(sid, "msg_a1"), false, "stop clears live-streamed eligibility");
      markLiveStreamedAssistantMessage(sid, "msg_a1");
      assertEqual(isLiveStreamedAssistantMessage(sid, "msg_a1"), false, "late SSE delta after stop cannot re-arm eligibility");
      assertEqual(isLiveAssistantTurnCompletedNormally(sid, "msg_a1"), false, "interrupted session cannot autoStart");
    } finally {
      clearSessionInterrupted(sid);
      clearSessionLiveStreamedMessages(sid);
    }
  });

  it("preserves unknown/self dependencies in parseSubtaskPlanBlock and classifies HTTP error status", () => {
    const unknown = parseSubtaskPlanBlock(
      JSON.stringify({
        title: "Missing prereq",
        autoStart: true,
        tasks: [{ id: "step-1", prompt: "Run", dependsOn: ["missing-step"] }],
      })
    );
    assertDeepEqual(unknown?.tasks[0].dependsOn, ["missing-step"]);
    assertDeepEqual(unknown?.validationError, {
      error: "unknown-dependency",
      taskID: "step-1",
      depID: "missing-step",
    });

    assertEqual(httpErrorStatus(new Error("HTTP 404: not found")), 404);
    assertEqual(httpErrorStatus(new Error("HTTP 503: service unavailable")), 503);
    assertEqual(httpErrorStatus(new Error("network down")), null);
  });

  it("flags malformed dependsOn formats and duplicate task IDs without dropping or redirecting dependencies", () => {
    // 1. Single-string dependsOn must not be silently dropped; draft preserves it and attaches validationError
    const singleStrDep = parseSubtaskPlanBlock(
      JSON.stringify({
        title: "String dep",
        autoStart: true,
        tasks: [
          { id: "build", prompt: "Build project" },
          { id: "deploy", prompt: "Deploy project", dependsOn: "build" },
        ],
      })
    );
    assertDeepEqual(singleStrDep?.tasks[1].dependsOn, ["build"]);
    assertDeepEqual(singleStrDep?.validationError, {
      error: "invalid-dependencies",
      taskID: "deploy",
    });

    // 2. Non-string array element or blank entry inside dependsOn is flagged
    const nonStringItem = parseSubtaskPlanBlock(
      JSON.stringify({
        title: "Non-string array dep",
        autoStart: true,
        tasks: [
          { id: "build", prompt: "Build project" },
          { id: "deploy", prompt: "Deploy project", dependsOn: ["build", 123] },
        ],
      })
    );
    assertDeepEqual(nonStringItem?.tasks[1].dependsOn, ["build", "123"]);
    assertDeepEqual(nonStringItem?.validationError, {
      error: "invalid-dependencies",
      taskID: "deploy",
    });

    // 3. Duplicate task IDs must NOT be silently renamed to check-2 or redirect dependents to check-2
    const dupIDs = parseSubtaskPlanBlock(
      JSON.stringify({
        title: "Duplicate check tasks",
        autoStart: true,
        tasks: [
          { id: "check", prompt: "Run lint" },
          { id: "check", prompt: "Run unit tests" },
          { id: "deploy", prompt: "Deploy", dependsOn: ["check"] },
        ],
      })
    );
    assertEqual(dupIDs?.tasks[0].id, "check");
    assertEqual(dupIDs?.tasks[1].id, "check");
    assertDeepEqual(dupIDs?.tasks[2].dependsOn, ["check"]);
    assertDeepEqual(dupIDs?.validationError, {
      error: "duplicate-task-id",
      taskID: "check",
    });

    // 4. Case/sanitization collisions ("Check" vs "check") also keep duplicate ID and flag error
    const dupSanitized = parseSubtaskPlanBlock(
      JSON.stringify({
        title: "Sanitized collision",
        autoStart: true,
        tasks: [
          { id: "Check", prompt: "Lint" },
          { id: "check", prompt: "Test" },
          { id: "deploy", prompt: "Deploy", dependsOn: ["Check"] },
        ],
      })
    );
    assertEqual(dupSanitized?.tasks[0].id, "check");
    assertEqual(dupSanitized?.tasks[1].id, "check");
    assertDeepEqual(dupSanitized?.tasks[2].dependsOn, ["Check"]);
    assertDeepEqual(dupSanitized?.validationError, {
      error: "duplicate-task-id",
      taskID: "check",
    });

    // 5. Object dependsOn and duplicate raw non-ASCII IDs are preserved/flagged explicitly
    const objDep = parseSubtaskPlanBlock(
      JSON.stringify({
        title: "Object dep",
        autoStart: true,
        tasks: [
          { id: "build", prompt: "Build" },
          { id: "deploy", prompt: "Deploy", dependsOn: { id: "build" } },
        ],
      })
    );
    assertDeepEqual(objDep?.tasks[1].dependsOn, ['{"id":"build"}']);
    assertDeepEqual(objDep?.validationError, {
      error: "invalid-dependencies",
      taskID: "deploy",
    });

    const nonAsciiID = "\u68c0\u67e5";
    const dupNonAscii = parseSubtaskPlanBlock(
      JSON.stringify({
        title: "Duplicate non-ASCII IDs",
        autoStart: true,
        tasks: [
          { id: nonAsciiID, prompt: "Lint" },
          { id: nonAsciiID, prompt: "Test" },
        ],
      })
    );
    assertDeepEqual(dupNonAscii?.validationError, {
      error: "duplicate-task-id",
      taskID: nonAsciiID,
    });

    // 6. buildConvoyTaskSpecs rejects duplicate IDs explicitly
    assertDeepEqual(
      buildConvoyTaskSpecs([
        { id: "check", title: "", prompt: "Lint", agent: "", depends: "", directory: "", targetPaths: [] },
        { id: "check", title: "", prompt: "Test", agent: "", depends: "", directory: "", targetPaths: [] },
      ]),
      { error: "duplicate-task-id", taskID: "check" }
    );
  });

  it("propagates normalize-scope 503 errors and deduplicates in-flight inline plan creates", async () => {
    const origFetch = globalThis.fetch;
    const key = "ses_inflight::msg_1:prt_1:b0::Test::task-1::hash";
    clearBoundInlineConvoyPlan(key);
    try {
      // 1. normalizeComparablePlansForRecovery must throw on HTTP 503 instead of swallowing
      globalThis.fetch = (async () =>
        new Response(JSON.stringify({ error: "service unavailable" }), { status: 503 })) as typeof fetch;
      let caughtStatus: number | null = null;
      try {
        await normalizeComparablePlansForRecovery("/repo", [
          { title: "P", tasks: [{ id: "t1", prompt: "Run", directory: "/alias/client" }] },
        ]);
      } catch (err) {
        caughtStatus = httpErrorStatus(err);
      }
      assertEqual(caughtStatus, 503, "normalizeComparablePlansForRecovery must propagate HTTP 503");

      // 2. startInlineConvoyPlan shares a single in-flight POST per cardKey and prevents late overwrite
      let postCalls = 0;
      let resolveFirst!: (res: Response) => void;
      globalThis.fetch = (async () => {
        postCalls++;
        return new Promise<Response>((resolve) => {
          resolveFirst = resolve;
        });
      }) as typeof fetch;

      const req = {
        directory: "/repo",
        concurrency: 1,
        tasks: [{ id: "task-1", prompt: "Do work" }],
      };
      const p1 = startInlineConvoyPlan(key, req);
      assertEqual(isInlineConvoyCreating(key), true, "cardKey reports creating while POST is in flight");
      const p2 = startInlineConvoyPlan(key, req);
      assertEqual(postCalls, 1, "second concurrent startInlineConvoyPlan reuses in-flight request");
      assertEqual(p1, p2, "returns identical in-flight promise");

      // Simulate a newer binding winning before the slow first POST resolves
      bindInlineConvoyPlan(key, "plan_newer");
      resolveFirst(
        Response.json({
          id: "plan_stale_first",
          title: "First",
          directory: "/repo",
          concurrency: 1,
          status: "running",
          createdAt: 1,
          updatedAt: 1,
          tasks: [{ id: "task-1", prompt: "Do work", status: "running" }],
        })
      );
      await p1;
      assertEqual(
        getBoundInlineConvoyPlanID(key),
        "plan_newer",
        "late create response must not overwrite a newer card binding"
      );
      assertEqual(isInlineConvoyCreating(key), false, "creating flag clears once settled");
    } finally {
      clearBoundInlineConvoyPlan(key);
      globalThis.fetch = origFetch;
    }
  });

  it("pauses background autoStart when directory ownership is unconfirmed and matches uppercase plan tags", async () => {
    const origFetch = globalThis.fetch;
    const prevRoot = workspace.rootDir;
    const prevProjectID = workspace.activeProjectID;
    const prevActiveSid = workspace.activeSessionID;
    const prevSessions = workspace.sessions;
    const sidA = "ses_fg_proj_a";
    const sidB = "ses_bg_proj_b";
    const sidUnknown = "ses_bg_unindexed";
    const created: Array<Record<string, unknown>> = [];

    assertTrue(isSubtaskPlanCodeBlockLang("HOXI-SUBTASKS"), "uppercase HOXI-SUBTASKS lang recognized");
    assertTrue(mayContainSubtaskPlanCodeBlock("```HOXI-SUBTASKS\n{}\n```"), "uppercase HOXI-SUBTASKS prefilter matches");
    assertTrue(mayContainSubtaskPlanCodeBlock("```Hoxi-Convoy\n{}\n```"), "mixed-case Hoxi-Convoy prefilter matches");
    assertTrue(mayContainSubtaskPlanCodeBlock("```SUBTASKS-PLAN\n{}\n```"), "uppercase SUBTASKS-PLAN prefilter matches");
    assertEqual(
      extractVisibleAssistantText("<think>\n```hoxi-subtasks\n{}\n```\n</think>\nVisible reply"),
      "Visible reply",
      "leading think block is stripped before visible-text scanning"
    );

    globalThis.fetch = (async (input, init) => {
      if (init?.method !== "POST" || String(input).split("?")[0] !== "/api/hoxi/orchestration/plans") return Response.json([]);
      const body = JSON.parse(String(init?.body || "{}")) as Record<string, unknown>;
      created.push(body);
      return Response.json({
        id: `plan_dir_${created.length}`,
        parentSessionID: body.parentSessionID,
        title: String(body.title || "Convoy"),
        directory: String(body.directory || ""),
        concurrency: 1,
        status: "running",
        createdAt: 1,
        updatedAt: 1,
        tasks: [],
      });
    }) as typeof fetch;

    try {
      setWorkspace({
        rootDir: "/proj-a",
        activeProjectID: "proj_a",
        activeSessionID: sidA,
        sessions: [{ id: sidA, title: "A", directory: "/proj-a", projectID: "proj_a", time: { created: 1, updated: 1 } }],
      });
      setWorkspace("sessionIndex", sidB, { projectID: "proj_b", managed: true, updated: 1 });
      assertEqual(resolveInlineConvoyDirectory(sidA), "/proj-a", "active project A session resolves to /proj-a");
      assertEqual(resolveInlineConvoyDirectory(sidB), "", "background project B session without directory returns empty");
      assertEqual(resolveInlineConvoyDirectory(sidUnknown), "", "unindexed background session never falls back to /proj-a");

      const upperPlan = JSON.stringify({
        title: "Uppercase BG Plan",
        autoStart: true,
        concurrency: 1,
        tasks: [{ id: "t1", prompt: "Run in project B" }],
      });
      setWorkspace("messagesBySession", sidB, [
        {
          info: { id: "msg_b1", sessionID: sidB, role: "assistant", finish: "stop", time: { created: 10, completed: 20 } },
          parts: [
            {
              id: "prt_b1",
              sessionID: sidB,
              messageID: "msg_b1",
              type: "text",
              text: "```HOXI-SUBTASKS\n" + upperPlan + "\n```",
            },
          ],
        },
      ]);
      markLiveStreamedAssistantMessage(sidB, "msg_b1");
      setWorkspace("statusBySession", sidB, { type: "idle" });

      autoStartLiveTurnConvoyPlans(sidB);
      assertEqual(created.length, 0, "unconfirmed directory pauses autoStart without falling back to /proj-a");
      assertEqual(isLiveStreamedAssistantMessage(sidB, "msg_b1"), true, "paused live turn remains pending for confirmed directory");

      indexSession({ id: sidB, title: "B", directory: "/proj-b", projectID: "proj_b", time: { created: 1, updated: 2 } });
      assertEqual(resolveInlineConvoyDirectory(sidB), "/proj-b", "confirmed directory resolves to /proj-b");
      autoStartLiveTurnConvoyPlans(sidB);
      await new Promise<void>((resolve) => setTimeout(resolve, 10));
      assertEqual(created.length, 1, "confirmed directory resumes autoStart for uppercase HOXI-SUBTASKS block");
      assertEqual(created[0].directory, "/proj-b", "create request targets project B directory");
      assertEqual(created[0].parentSessionID, sidB, "create request targets background session B");
    } finally {
      clearSessionLiveStreamedMessages(sidB);
      setWorkspace({
        rootDir: prevRoot,
        activeProjectID: prevProjectID,
        activeSessionID: prevActiveSid,
        sessions: prevSessions,
      });
      globalThis.fetch = origFetch;
    }
  });

  it("clears stale exact binding on HTTP 404 only when unchanged, while keeping bindings on 503", async () => {
    const origFetch = globalThis.fetch;
    const key404 = "ses_404::msg_404:prt_404:b0::Test::t1::hash404";
    const keyRace = "ses_404::msg_race:prt_race:b0::Test::t1::hashrace";
    const key503 = "ses_404::msg_503:prt_503:b0::Test::t1::hash503";
    const parsed = parseSubtaskPlanBlock(
      JSON.stringify({ title: "Test", concurrency: 1, tasks: [{ id: "t1", prompt: "Run" }] })
    )!;
    let resolveRace!: (res: Response) => void;
    globalThis.fetch = (async (input) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.includes("plan_gone_404")) {
        return new Response(JSON.stringify({ error: "not found" }), { status: 404 });
      }
      if (url.includes("plan_race_404")) {
        return new Promise<Response>((resolve) => {
          resolveRace = resolve;
        });
      }
      return new Response(JSON.stringify({ error: "unavailable" }), { status: 503 });
    }) as typeof fetch;

    try {
      bindInlineConvoyPlan(key404, "plan_gone_404");
      const res404 = await restoreInlineConvoyPlan(parsed, "ses_404", key404, "legacy_404");
      assertEqual(res404, null, "404 returns null");
      assertEqual(getBoundInlineConvoyPlanID(key404), undefined, "404 clears stale unchanged binding");

      bindInlineConvoyPlan(keyRace, "plan_race_404");
      const racePromise = restoreInlineConvoyPlan(parsed, "ses_404", keyRace, "legacy_race");
      bindInlineConvoyPlan(keyRace, "plan_newer_binding");
      resolveRace(new Response(JSON.stringify({ error: "not found" }), { status: 404 }));
      await racePromise;
      assertEqual(
        getBoundInlineConvoyPlanID(keyRace),
        "plan_newer_binding",
        "stale 404 must not clear a newer binding"
      );

      bindInlineConvoyPlan(key503, "plan_temp_503");
      let caught = 0;
      try {
        await restoreInlineConvoyPlan(parsed, "ses_404", key503, "legacy_503");
      } catch (err) {
        caught = httpErrorStatus(err) ?? 0;
      }
      assertEqual(caught, 503, "503 rethrows for retry UI");
      assertEqual(getBoundInlineConvoyPlanID(key503), "plan_temp_503", "503 preserves existing binding");
    } finally {
      clearBoundInlineConvoyPlan(key404);
      clearBoundInlineConvoyPlan(keyRace);
      clearBoundInlineConvoyPlan(key503);
      globalThis.fetch = origFetch;
    }
  });

  it("matches additional workspace folder scopes and emits multi-root worktree paths", async () => {
    const serverPlan = {
      id: "plan_multi",
      title: "CutArk Refactor",
      directory: "/Users/hugh/code/hoxi/cutark",
      parentSessionID: "ses_cutark",
      concurrency: 3,
      status: "succeeded" as const,
      createdAt: 1,
      updatedAt: 2,
      mergedAt: 3,
      tasks: [
        {
          id: "web",
          prompt: "Update web",
          targetPaths: ["web/video-editor"],
          status: "succeeded" as const,
          sessionID: "ses_web",
        },
        {
          id: "local",
          workspaceDir: "/Users/hugh/code/hoxi/apps/cutark",
          directory: "/Users/hugh/code/hoxi/apps/cutark",
          targetPaths: ["src/hoxi/media-stream.ts", "tests"],
          prompt: "Update local app",
          status: "succeeded" as const,
          sessionID: "ses_local",
        },
      ],
    };
    const cardWithAbsTargets = {
      title: "CutArk Refactor",
      tasks: [
        { id: "web", prompt: "Update web", targetPaths: ["/Users/hugh/code/hoxi/cutark/web/video-editor"] },
        {
          id: "local",
          directory: "/Users/hugh/code/hoxi/apps/cutark/",
          targetPaths: ["/Users/hugh/code/hoxi/apps/cutark/src/hoxi/media-stream.ts", "tests"],
          prompt: "Update local app",
        },
      ],
    };
    assertTrue(
      doesConvoyPlanMatchSubtaskPlan(serverPlan, cardWithAbsTargets, "ses_cutark", "/Users/hugh/code/hoxi/cutark"),
      "additional workspace folder task matches both relative and absolute targetPaths"
    );
    assertTrue(
      !hasContradictingExplicitSubtaskScope(serverPlan, cardWithAbsTargets, "/Users/hugh/code/hoxi/cutark"),
      "matching additional workspace folder scope is not contradicting"
    );

    const serverSubdirPlan = {
      ...serverPlan,
      tasks: [
        {
          id: "sub",
          workspaceDir: "/Users/hugh/code/hoxi/apps/cutark",
          directory: "/Users/hugh/code/hoxi/apps/cutark/src/hoxi",
          targetPaths: ["src/hoxi/media-stream.ts"],
          prompt: "Edit subdir",
          status: "succeeded" as const,
          sessionID: "ses_sub",
        },
      ],
    };
    const cardSubdirPlan = {
      title: "CutArk Refactor",
      tasks: [
        {
          id: "sub",
          directory: "/Users/hugh/code/hoxi/apps/cutark/src/hoxi",
          targetPaths: ["/Users/hugh/code/hoxi/apps/cutark/src/hoxi/media-stream.ts"],
          prompt: "Edit subdir",
        },
      ],
    };
    assertTrue(
      doesConvoyPlanMatchSubtaskPlan(serverSubdirPlan, cardSubdirPlan, "ses_cutark", "/Users/hugh/code/hoxi/cutark"),
      "subdirectory of additional workspace folder matches absolute targetPaths against workspaceDir"
    );

    const summaryPrompt = buildConvoyCompletionSummaryPrompt(serverPlan);
    assertTrue(
      summaryPrompt.includes("additional workspace folder"),
      "multi-root completion prompt notes additional workspace folder merge"
    );
    const conflictPrompt = buildConvoyConflictResolutionPrompt(serverPlan, "conflict");
    assertTrue(
      conflictPrompt.includes("`.hoxi/worktrees/ses_web`"),
      "primary root task uses relative worktree path"
    );
    assertTrue(
      conflictPrompt.includes("`/Users/hugh/code/hoxi/apps/cutark/.hoxi/worktrees/ses_local`"),
      "additional root task uses its own repository worktree path"
    );

    const origFetch = globalThis.fetch;
    let capturedBody = "";
    globalThis.fetch = (async (_input, init) => {
      capturedBody = typeof init?.body === "string" ? init.body : "";
      return new Response(
        JSON.stringify({
          directory: "/Users/hugh/code/hoxi/cutark",
          tasks: [
            { directory: "/Users/hugh/code/hoxi/apps/cutark", targetPaths: ["src/hoxi/media-stream.ts"], valid: true },
          ],
        }),
        { status: 200, headers: { "Content-Type": "application/json" } }
      );
    }) as typeof fetch;
    try {
      await normalizeComparablePlansForRecovery(
        "/Users/hugh/code/hoxi/cutark",
        [{ title: "CutArk Refactor", tasks: [cardWithAbsTargets.tasks[1]] }],
        "ses_cutark"
      );
      const parsedBody = JSON.parse(capturedBody) as { parentSessionID?: string };
      assertEqual(parsedBody.parentSessionID, "ses_cutark", "normalize-scope forwards parentSessionID");
    } finally {
      globalThis.fetch = origFetch;
    }
  });
});
