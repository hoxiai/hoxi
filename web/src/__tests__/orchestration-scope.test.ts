// web/src/__tests__/orchestration-scope.test.ts
import {
  applyStreamFrameBatch,
  buildConvoyTaskSpecs,
  clearSessionLiveStreamedMessages,
  doesConvoyPlanMatchSubtaskPlan,
  hasContradictingExplicitSubtaskScope,
  isLiveStreamedAssistantMessage,
  normalizeScopePathForCompare,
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
});
