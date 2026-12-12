// web/src/__tests__/task-overview-execution.test.ts
import type { MessagePart, SessionInfo } from "../services/sse-types";
import {
  buildTaskOverview,
  forgetSessionTaskOverview,
  isTaskNodeExpanded,
  summarizeTaskSessionExecution,
  toggleTaskNodeExpanded,
} from "../store/task-overview";
import { setWorkspace, type MessageTurn } from "../store/workspace";
import { assertDeepEqual, assertEqual, describe, it } from "./test-harness";

function session(id: string, parentID?: string, created = 1): SessionInfo {
  return {
    id,
    title: id,
    ...(parentID ? { parentID } : {}),
    time: { created, updated: created },
  };
}

describe("task overview inline execution and root anchoring", () => {
  it("anchors the subagents tree to the root session even while viewing a child session", () => {
    const root = "ses_anchor_root";
    const childA = "ses_anchor_child_a";
    const childB = "ses_anchor_child_b";
    const grandchild = "ses_anchor_grandchild";
    setWorkspace({
      activeSessionID: childA,
      sessions: [
        session(root, undefined, 1),
        session(childA, root, 2),
        session(childB, root, 3),
        session(grandchild, childA, 4),
      ],
      messagesBySession: {},
      statusBySession: { [childB]: { type: "busy" } },
      interruptedBySession: {},
    });

    const groups = buildTaskOverview([]);
    const subagentNodes = groups[1].nodes;
    assertDeepEqual(
      subagentNodes.map((n) => n.sessionID),
      [childA, childB],
      "sibling subagents stay visible when activeSessionID is a child session"
    );
    assertDeepEqual(
      subagentNodes[0].children.map((n) => n.sessionID),
      [grandchild],
      "nested descendants remain attached under their parent subagent"
    );
    assertEqual(subagentNodes[1].status, "running");
  });

  it("supports explicit defaultExpanded overrides for session-backed rows while preserving LRU cleanup", () => {
    const nodeID = "subagent:ses_exec_toggle";
    assertEqual(isTaskNodeExpanded(nodeID, 0, false), false, "session row defaults to collapsed at depth 0");
    assertEqual(isTaskNodeExpanded("convoy:plan_1", 0), true, "container row still defaults to expanded at depth 0");

    toggleTaskNodeExpanded(nodeID, 0, false);
    assertEqual(isTaskNodeExpanded(nodeID, 0, false), true, "first toggle expands session row");

    toggleTaskNodeExpanded(nodeID, 0, false);
    assertEqual(isTaskNodeExpanded(nodeID, 0, false), false, "second toggle collapses session row");

    toggleTaskNodeExpanded(nodeID, 0, false);
    forgetSessionTaskOverview(["ses_exec_toggle"]);
    assertEqual(isTaskNodeExpanded(nodeID, 0, false), false, "forgetSessionTaskOverview resets expansion state");
  });

  it("summarizes tool steps, reasoning, stripped assistant replies, and errors for inline preview", () => {
    assertDeepEqual(summarizeTaskSessionExecution(undefined), {
      loaded: false,
      stepCount: 0,
      hasReasoning: false,
      latestReply: "",
      errorMessage: "",
    });

    const turns: MessageTurn[] = [
      {
        info: { id: "msg_u1", sessionID: "ses_sum", role: "user", time: { created: 1 } },
        parts: [{ id: "prt_u1", sessionID: "ses_sum", messageID: "msg_u1", type: "text", text: "Audit perf" }],
      },
      {
        info: {
          id: "msg_a1",
          sessionID: "ses_sum",
          role: "assistant",
          time: { created: 2, completed: 3 },
          error: { name: "UpstreamError", data: { message: "rate limited" } },
        },
        parts: [
          {
            id: "prt_r1",
            sessionID: "ses_sum",
            messageID: "msg_a1",
            type: "reasoning",
            text: "Inspecting workspace components",
            time: { start: 2, end: 2 },
          },
          {
            id: "prt_t1",
            sessionID: "ses_sum",
            messageID: "msg_a1",
            type: "tool",
            callID: "call_1",
            tool: "read",
            state: { status: "completed", input: { filePath: "web/src/App.tsx" }, output: "", title: "", metadata: {}, time: { start: 2, end: 2 } },
          } as MessagePart,
          {
            id: "prt_todo",
            sessionID: "ses_sum",
            messageID: "msg_a1",
            type: "tool",
            callID: "call_2",
            tool: "todowrite",
            state: { status: "completed", input: { todos: [] }, output: "", title: "", metadata: {}, time: { start: 2, end: 2 } },
          } as MessagePart,
          {
            id: "prt_txt",
            sessionID: "ses_sum",
            messageID: "msg_a1",
            type: "text",
            text: "<think>private scratchpad</think>\nAudit complete: found 2 slow selectors.",
          },
        ],
      },
    ];

    assertDeepEqual(summarizeTaskSessionExecution(turns), {
      loaded: true,
      stepCount: 1,
      hasReasoning: true,
      latestReply: "Audit complete: found 2 slow selectors.",
      errorMessage: "rate limited",
    });
  });
});
