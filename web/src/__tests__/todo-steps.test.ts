// web/src/__tests__/todo-steps.test.ts
import {
  buildTaskOverview,
  extractTodoItemsFromPart,
  findLatestTodoPart,
  isTodoReadOrWriteTool,
  isTodoWriteTool,
  normalizeTodoItems,
  normalizeTodoStatus,
  setWorkspace,
  type MessageTurn,
} from "../store/workspace";
import { isTodoToolPart } from "../components/timeline/context-activity-parts";
import {
  formatToolDisplayName,
  isEditingTool,
  isTodoTool,
  kiloToolIconName,
} from "../components/timeline/tool-taxonomy";
import { resolveToolTodoItems } from "../components/timeline/tool-card-state";
import {
  collectCycleStepItems,
  isTodoListStale,
  summarizeTodoActivity,
} from "../components/timeline/task-progress-helpers";
import type { MessagePart, ToolPart } from "../services/sse-types";
import { assertDeepEqual, assertEqual, assertTrue, describe, it } from "./test-harness";

const sid = "ses_steps";

function toolPart(
  id: string,
  tool: string,
  input: Record<string, unknown>,
  metadata: Record<string, unknown> = {}
): ToolPart {
  return {
    id,
    sessionID: sid,
    messageID: "msg_a",
    type: "tool",
    callID: id,
    tool,
    state: {
      status: "completed",
      input,
      output: "OK",
      title: "",
      metadata,
      time: { start: 1, end: 2 },
    },
  };
}

describe("todo and update_steps normalization", () => {
  it("classifies update_steps and write_todos as checklist tools, never edit tools", () => {
    for (const tool of ["todowrite", "todo_write", "write_todos", "update_steps", "update_plan"]) {
      assertTrue(isTodoWriteTool(tool), `${tool} should be todo write`);
      assertTrue(isTodoReadOrWriteTool(tool), `${tool} should be todo read/write`);
      assertTrue(isTodoTool(tool), `${tool} should be todo tool`);
      assertEqual(isEditingTool(tool), false, `${tool} must not be editing tool`);
      assertEqual(kiloToolIconName(tool), "checklist", `${tool} icon`);
      assertTrue(formatToolDisplayName(tool) !== tool, `${tool} display name should be localized`);
      assertTrue(isTodoToolPart(toolPart("p1", tool, {})), `${tool} should fold as todo part`);
    }
    // Qoder task board tools remain visible work steps, not folded todo parts.
    assertTrue(isTodoTool("taskcreate"));
    assertEqual(isTodoToolPart(toolPart("p_q", "taskcreate", {})), false);
  });

  it("extracts and normalizes historical Antigravity update_steps payloads", () => {
    const part = toolPart("prt_steps", "update_steps", {
      steps: [
        { status: "done", title: "Implement backend resolution" },
        { status: "in_progress", title: "Format UI checklist" },
        { status: "skipped", title: "Optional migration" },
        { status: "failed", title: "Flaky smoke check" },
        { status: "pending", title: "Final verification" },
      ],
    });
    const extracted = extractTodoItemsFromPart(part);
    assertDeepEqual(extracted, [
      { content: "Implement backend resolution", status: "completed" },
      { content: "Format UI checklist", status: "in_progress" },
      { content: "Optional migration", status: "cancelled" },
      { content: "Flaky smoke check", status: "failed" },
      { content: "Final verification", status: "pending" },
    ]);
    assertDeepEqual(resolveToolTodoItems(part), extracted);

    const normalized = normalizeTodoItems(extracted, false, true);
    assertDeepEqual(
      normalized.map((item) => item.status),
      ["completed", "interrupted", "cancelled", "failed", "pending"]
    );
    assertEqual(normalizeTodoStatus("done"), "completed");
    assertEqual(normalizeTodoStatus("skipped"), "cancelled");
    assertEqual(normalizeTodoStatus("failed"), "failed");
  });

  it("extracts Gemini write_todos and Codex update_plan variants", () => {
    const gemini = toolPart("prt_g", "write_todos", {
      todos: [{ description: "Audit hooks", status: "in_progress" }],
    });
    assertDeepEqual(extractTodoItemsFromPart(gemini), [
      { content: "Audit hooks", status: "in_progress" },
    ]);

    const codex = toolPart("prt_c", "update_plan", {
      plan: [{ step: "Patch CLI bridge", status: "completed" }],
    });
    assertDeepEqual(extractTodoItemsFromPart(codex), [
      { content: "Patch CLI bridge", status: "completed" },
    ]);
  });

  it("feeds TaskProgress, TaskOverview, and staleness tracking from persisted update_steps", () => {
    const turns: MessageTurn[] = [
      { info: { id: "msg_u", sessionID: sid, role: "user", time: { created: 1 } }, parts: [] },
      {
        info: { id: "msg_a", sessionID: sid, role: "assistant", time: { created: 2 } },
        parts: [
          toolPart("prt_r", "read", { filePath: "a.go" }),
          toolPart("prt_steps", "update_steps", {
            steps: [
              { status: "done", title: "Done step" },
              { status: "failed", title: "Failed step" },
              { status: "skipped", title: "Skipped step" },
            ],
          }),
          toolPart("prt_b1", "bash", { command: "go test ./..." }),
          toolPart("prt_b2", "bash", { command: "go vet ./..." }),
          toolPart("prt_b3", "bash", { command: "go build ./..." }),
        ] as MessagePart[],
      },
    ];
    const latest = findLatestTodoPart(turns);
    assertEqual(latest?.partID, "prt_steps");
    const steps = collectCycleStepItems(turns, sid, false, latest?.partID);
    const summary = summarizeTodoActivity(steps);
    assertEqual(summary.stepsDone, 4);
    assertEqual(summary.stepsSinceTodo, 3);
    const normalized = normalizeTodoItems(latest!.todos, false, false);
    assertEqual(isTodoListStale(normalized, summary), false, "all terminal statuses (completed/failed/cancelled) are never stale");

    setWorkspace("activeSessionID", sid);
    setWorkspace("messagesBySession", sid, turns);
    const groups = buildTaskOverview([]);
    const todoGroup = groups.find((g) => g.id === "todos");
    assertTrue(Boolean(todoGroup), "expected todos group in task overview");
    assertDeepEqual(
      todoGroup!.nodes.map((n) => ({ title: n.title, status: n.status })),
      [
        { title: "Done step", status: "succeeded" },
        { title: "Failed step", status: "failed" },
        { title: "Skipped step", status: "cancelled" },
      ]
    );
  });
});
