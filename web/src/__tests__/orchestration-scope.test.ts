// web/src/__tests__/orchestration-scope.test.ts
import {
  applyStreamFrameBatch,
  buildConvoyTaskSpecs,
  clearSessionInterrupted,
  clearSessionLiveStreamedMessages,
  doesConvoyPlanMatchSubtaskPlan,
  hasContradictingExplicitSubtaskScope,
  httpErrorStatus,
  isLiveAssistantTurnCompletedNormally,
  isLiveStreamedAssistantMessage,
  markLiveStreamedAssistantMessage,
  markSessionInterrupted,
  normalizeScopePathForCompare,
  parseSubtaskPlanBlock,
  setWorkspace,
  upsertMessagePart,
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

      // Normal completion returns true
      setWorkspace("messagesBySession", sid, [
        {
          info: { id: "msg_a1", sessionID: sid, role: "assistant", finish: "stop", time: { created: 100, completed: 200 } },
          parts: [{ id: "prt_1", sessionID: sid, messageID: "msg_a1", type: "text", text: "plan" }],
        },
      ]);
      assertEqual(isLiveAssistantTurnCompletedNormally(sid, "msg_a1"), true, "normally completed live turn is eligible");

      // Aborted finish or error rejects even if idle and completed timestamp is present
      setWorkspace("messagesBySession", sid, [
        {
          info: { id: "msg_a1", sessionID: sid, role: "assistant", finish: "aborted", time: { created: 100, completed: 200 } },
          parts: [{ id: "prt_1", sessionID: sid, messageID: "msg_a1", type: "text", text: "plan" }],
        },
      ]);
      assertEqual(isLiveAssistantTurnCompletedNormally(sid, "msg_a1"), false, "aborted turn is rejected");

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
});
