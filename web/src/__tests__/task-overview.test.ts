// web/src/__tests__/task-overview.test.ts
import type { MessagePart, SessionInfo } from "../services/sse-types";
import {
  buildTaskOverview,
  dismissTaskOverviewNode,
  forgetSessionTaskOverview,
  isTaskNodeExpanded,
  restoreTaskOverviewNode,
  toggleTaskNodeExpanded,
} from "../store/task-overview";
import {
  bindInlineConvoyPlan,
  buildConvoyCompletionSummaryPrompt,
  buildConvoyTaskSpecs,
  buildProposeSubtasksPrompt,
  clearBoundInlineConvoyPlan,
  computeLegacySubtaskPlanCardKey,
  computeSubtaskPlanCardKey,
  formatConvoyElapsed,
  formatConvoyScopeSummary,
  formatConvoyTargetPaths,
  formatConvoyTaskTitle,
  getBoundInlineConvoyPlanID,
  getCachedConvoyPlan,
  isConvoyPlanSettled,
  isSubtaskPlanCodeBlockLang,
  isSubtaskRowExpanded,
  MAX_CONVOY_TARGET_PATHS,
  parseConvoyTargetPaths,
  parseConvoyTargetPathsDetailed,
  parseSubtaskPlanBlock,
  parseSubtasksCommand,
  recordSessionConvoyPlan,
  setSubtaskRowsExpanded,
  setWorkspace,
  sortConvoyTasksForMonitor,
  spawnBackgroundSubtask,
  summarizeConvoyPlanCounts,
  toggleSubtaskRowExpanded,
  workspace,
  type ConvoyPlan,
} from "../store/workspace";
import { assertDeepEqual, assertEqual, assertTrue, describe, it } from "./test-harness";

function session(id: string, parentID?: string, created = 1): SessionInfo {
  return {
    id,
    title: id,
    ...(parentID ? { parentID } : {}),
    time: { created, updated: created },
  };
}

function convoyPlan(overrides: Partial<ConvoyPlan> & Pick<ConvoyPlan, "id" | "status" | "tasks">): ConvoyPlan {
  return {
    title: "Convoy",
    directory: "/repo",
    concurrency: 2,
    createdAt: 1,
    updatedAt: 2,
    ...overrides,
  };
}

describe("unified task overview", () => {
  it("removes only the selected finished convoy attempt, keeping dependencies and retry results", () => {
    const root = "ses_dismiss_convoy";
    setWorkspace({ activeSessionID: root, sessions: [session(root)], statusBySession: {} });
    const plan = convoyPlan({
      id: "plan_dismiss",
      parentSessionID: root,
      status: "running",
      tasks: [
        { id: "a", prompt: "First task", status: "failed", endedAt: 2 },
        { id: "b", prompt: "Second task", status: "running", dependsOn: ["a"] },
      ],
    });
    const plans = () => buildTaskOverview([plan])[0].nodes;
    const [parent] = plans();
    assertEqual(dismissTaskOverviewNode(parent), undefined);
    assertEqual(dismissTaskOverviewNode(parent.children[1]), undefined);
    const key = dismissTaskOverviewNode(parent.children[0])!;
    assertTrue(Boolean(key));
    try {
      assertDeepEqual(plans()[0].children.map((child) => child.detail), ["b"]);
      assertDeepEqual(plans()[0].children[0].dependsOn, ["a"]);
      assertEqual(plan.tasks.length, 2);

      const withOnlyFirstTask = () => buildTaskOverview([{ ...plan, status: "failed", tasks: [plan.tasks[0]] }])[0].nodes;
      assertEqual(withOnlyFirstTask().length, 0, "an empty finished plan is hidden as well");
      plan.tasks[0].status = "queued";
      assertEqual(plans()[0].children.length, 2, "queued retries must be visible");
      plan.tasks[0].status = "failed";
      plan.tasks[0].endedAt = 3;
      assertEqual(plans()[0].children.length, 2, "a new attempt gets a new result row");
    } finally {
      restoreTaskOverviewNode(key);
    }
  });

  it("restores a dismissed child session and never hides its descendants or running work", () => {
    const root = "ses_dismiss_root";
    const child = "ses_dismiss_child";
    const grandchild = "ses_dismiss_grandchild";
    setWorkspace({
      activeSessionID: root,
      sessions: [session(root), session(child, root), session(grandchild, child)],
      messagesBySession: {},
      statusBySession: { [grandchild]: { type: "busy" } },
      interruptedBySession: {},
    });
    const nodes = () => buildTaskOverview([])[1].nodes;
    const [childNode] = nodes();
    const key = dismissTaskOverviewNode(childNode)!;
    assertTrue(Boolean(key));
    try {
      assertDeepEqual(nodes().map((node) => node.sessionID), [grandchild]);
      assertEqual(dismissTaskOverviewNode(nodes()[0]), undefined);
      assertEqual(workspace.sessions.find((item) => item.id === child)?.parentID, root);
      setWorkspace("statusBySession", child, { type: "busy" });
      assertEqual(nodes()[0].sessionID, child);
      assertEqual(dismissTaskOverviewNode(childNode), undefined, "a stale row cannot dismiss a now busy session");
      setWorkspace("statusBySession", child, { type: "idle" });
      assertEqual(nodes()[0].sessionID, grandchild);
    } finally {
      restoreTaskOverviewNode(key);
    }
    assertEqual(nodes()[0].sessionID, child);
  });

  it("maps a convoy containing the active session and nests its tasks", () => {
    setWorkspace({
      activeSessionID: "ses_task_root",
      sessions: [
        session("ses_task_root"),
        session("ses_task_child", "ses_task_root", 2),
        session("ses_task_grandchild", "ses_task_child", 3),
      ],
      messagesBySession: {},
      statusBySession: {},
      interruptedBySession: {},
    });
    const plans: ConvoyPlan[] = [
      convoyPlan({
        id: "plan_live",
        status: "running",
        tasks: [
          { id: "a", prompt: "First task", status: "succeeded", sessionID: "ses_task_root" },
          {
            id: "b",
            prompt: "Second task\nwith details",
            status: "running",
            sessionID: "ses_other",
            dependsOn: ["a"],
          },
        ],
      }),
      convoyPlan({
        id: "plan_old",
        status: "succeeded",
        tasks: [{ id: "x", prompt: "Old task", status: "succeeded", sessionID: "ses_unrelated" }],
      }),
    ];

    const groups = buildTaskOverview(plans);
    assertEqual(groups.length, 3);
    assertEqual(groups[0].nodes.length, 1);
    const planNode = groups[0].nodes[0];
    assertEqual(planNode.id, "convoy:plan_live");
    assertEqual(planNode.children.length, 2);
    assertEqual(planNode.children[1].title, "Second task");
    assertDeepEqual(planNode.children[1].dependsOn, ["a"]);

    assertEqual(groups[1].nodes.length, 1);
    assertEqual(groups[1].nodes[0].id, "subagent:ses_task_child");
    assertEqual(groups[1].nodes[0].children[0].id, "subagent:ses_task_grandchild");
    assertEqual(groups[2].nodes.length, 0);
  });

  it("maps the latest todo plan to unified task statuses", () => {
    const sessionID = "ses_task_todo";
    const todoPart = {
      id: "prt_todo",
      sessionID,
      messageID: "msg_a",
      type: "tool",
      callID: "call_todo",
      tool: "todowrite",
      state: {
        status: "completed",
        input: {
          todos: [
            { content: "Ship it", status: "in_progress" },
            { content: "Test it", status: "pending" },
            { content: "Done already", status: "completed" },
          ],
        },
        output: "",
        title: "",
        metadata: {},
        time: { start: 1, end: 2 },
      },
    } as MessagePart;
    setWorkspace({
      activeSessionID: sessionID,
      sessions: [session(sessionID)],
      messagesBySession: {
        [sessionID]: [
          { info: { id: "msg_u", sessionID, role: "user", time: { created: 1 } }, parts: [] },
          {
            info: { id: "msg_a", sessionID, role: "assistant", time: { created: 2 } },
            parts: [todoPart],
          },
        ],
      },
      statusBySession: { [sessionID]: { type: "busy" } },
      interruptedBySession: {},
    });

    const groups = buildTaskOverview([]);
    assertEqual(groups[1].nodes.length, 0);
    assertDeepEqual(
      groups[2].nodes.map((node) => [node.title, node.status]),
      [
        ["Ship it", "running"],
        ["Test it", "pending"],
        ["Done already", "succeeded"],
      ]
    );
  });

  it("reports errored subagents as failed and interrupted work consistently as cancelled", () => {
    setWorkspace({
      activeSessionID: "ses_root",
      sessions: [
        session("ses_root"),
        session("ses_err_child", "ses_root", 2),
        session("ses_int_child", "ses_root", 3),
      ],
      messagesBySession: {
        ses_err_child: [
          {
            info: {
              id: "msg_err",
              sessionID: "ses_err_child",
              role: "assistant",
              time: { created: 2 },
              error: { name: "Error", message: "boom" },
            } as never,
            parts: [],
          },
        ],
      },
      statusBySession: {},
      interruptedBySession: { ses_int_child: "stopped" },
    });

    const groups = buildTaskOverview([
      convoyPlan({ id: "plan_older", status: "running", updatedAt: 10, tasks: [] }),
      convoyPlan({ id: "plan_newer", status: "running", updatedAt: 20, tasks: [] }),
    ]);
    assertDeepEqual(
      groups[0].nodes.map((n) => n.id),
      ["convoy:plan_newer", "convoy:plan_older"]
    );
    assertDeepEqual(
      groups[1].nodes.map((n) => [n.id, n.status]),
      [
        ["subagent:ses_err_child", "failed"],
        ["subagent:ses_int_child", "cancelled"],
      ]
    );
  });

  it("keeps finished convoy plans visible for their parentSessionID and parses inline hoxi-subtasks blocks", () => {
    setWorkspace({
      activeSessionID: "ses_parent_main",
      sessions: [session("ses_parent_main")],
      messagesBySession: {},
      statusBySession: {},
      interruptedBySession: {},
    });
    const groups = buildTaskOverview([
      convoyPlan({
        id: "plan_from_parent",
        parentSessionID: "ses_parent_main",
        status: "succeeded",
        tasks: [{ id: "t1", prompt: "Subtask 1", status: "succeeded", sessionID: "ses_sub_1" }],
      }),
    ]);
    assertEqual(groups[0].nodes.length, 1);
    assertEqual(groups[0].nodes[0].id, "convoy:plan_from_parent");

    assertTrue(isSubtaskPlanCodeBlockLang("hoxi-subtasks"));
    assertTrue(isSubtaskPlanCodeBlockLang("HOXI-CONVOY"));
    assertEqual(isSubtaskPlanCodeBlockLang("json"), false);

    const parsed = parseSubtaskPlanBlock(
      JSON.stringify({
        title: "Auth Refactor",
        concurrency: 4,
        tasks: [
          { id: "Backend API", prompt: "Build endpoints" },
          { id: "Frontend UI", prompt: "Build components", dependsOn: ["Backend API"] },
        ],
      })
    );
    assertDeepEqual(parsed, {
      title: "Auth Refactor",
      concurrency: 4,
      tasks: [
        { id: "backend-api", prompt: "Build endpoints" },
        { id: "frontend-ui", prompt: "Build components", dependsOn: ["backend-api"] },
      ],
    });

    // Preserves invalid dependencies and attaches shared validationError for user correction
    const withInvalidDeps = parseSubtaskPlanBlock(
      JSON.stringify({
        title: "Bad Deps",
        autoStart: true,
        tasks: [
          { id: "Backend API", prompt: "Build endpoints", dependsOn: ["unknown", "Backend API"] },
        ],
      })
    );
    assertDeepEqual(withInvalidDeps?.tasks[0].dependsOn, ["unknown", "backend-api"]);
    assertDeepEqual(withInvalidDeps?.validationError, {
      error: "self-dependency",
      taskID: "backend-api",
    });

    const autoStartParsed = parseSubtaskPlanBlock(
      JSON.stringify({
        title: "Heartbeat Cron",
        autoStart: true,
        concurrency: 1,
        tasks: [{ id: "cron", prompt: "Add heartbeat cron" }],
      })
    );
    assertDeepEqual(autoStartParsed, {
      title: "Heartbeat Cron",
      concurrency: 1,
      tasks: [{ id: "cron", prompt: "Add heartbeat cron" }],
      autoStart: true,
    });

    // Flags cyclic dependency graphs via shared validationError while preserving draft
    const cyclic = parseSubtaskPlanBlock(
      JSON.stringify({
        tasks: [
          { id: "a", prompt: "step a", dependsOn: ["b"] },
          { id: "b", prompt: "step b", dependsOn: ["a"] },
        ],
      })
    );
    assertDeepEqual(cyclic?.validationError, { error: "dependency-cycle" });

    // Parses /subtasks, /convoy, and /subtask slash commands
    assertDeepEqual(parseSubtasksCommand("/subtasks split auth and ui"), {
      kind: "propose",
      goal: "split auth and ui",
    });
    assertDeepEqual(parseSubtasksCommand("/convoy"), { kind: "propose", goal: "" });
    assertDeepEqual(parseSubtasksCommand("/subtask fix flaky test"), {
      kind: "spawn",
      prompt: "fix flaky test",
    });
    assertDeepEqual(parseSubtasksCommand("/subtask"), { kind: "usage" });
    assertEqual(parseSubtasksCommand("normal prompt"), null);

    const proposePrompt = buildProposeSubtasksPrompt("Build X");
    assertTrue(proposePrompt.includes("```hoxi-subtasks"));
    assertTrue(proposePrompt.includes("fewest cohesive, self-contained subtasks"));
    assertEqual(proposePrompt.includes("Prefer 2–6"), false);
    const summaryPrompt = buildConvoyCompletionSummaryPrompt(
      convoyPlan({
        id: "plan_done",
        title: "Parallel Run",
        status: "succeeded",
        mergedAt: 100,
        tasks: [{ id: "api", prompt: "p", status: "succeeded", summary: "Added routes" }],
      })
    );
    assertTrue(summaryPrompt.includes("Added routes"));

    bindInlineConvoyPlan("card_key_1", "plan_123");
    assertEqual(getBoundInlineConvoyPlanID("card_key_1"), "plan_123");
    clearBoundInlineConvoyPlan("card_key_1");
    assertEqual(getBoundInlineConvoyPlanID("card_key_1"), undefined);

    toggleTaskNodeExpanded("todo:ses_cleanup:prt_1:0", 1);
    toggleTaskNodeExpanded("subagent:ses_cleanup", 1);
    assertEqual(isTaskNodeExpanded("todo:ses_cleanup:prt_1:0", 1), true);
    assertEqual(isTaskNodeExpanded("subagent:ses_cleanup", 1), true);
    setWorkspace({
      activeSessionID: "ses_cleanup_parent",
      sessions: [session("ses_cleanup_parent"), session("ses_cleanup", "ses_cleanup_parent")],
      messagesBySession: {},
      statusBySession: {},
      interruptedBySession: {},
    });
    const cleanupNode = buildTaskOverview([])[1].nodes[0];
    assertTrue(Boolean(dismissTaskOverviewNode(cleanupNode)));
    assertEqual(buildTaskOverview([])[1].nodes.length, 0);
    forgetSessionTaskOverview(["ses_cleanup"]);
    assertEqual(isTaskNodeExpanded("todo:ses_cleanup:prt_1:0", 1), false);
    assertEqual(isTaskNodeExpanded("subagent:ses_cleanup", 1), false);
    assertEqual(buildTaskOverview([])[1].nodes.length, 1, "forgetSessionTaskOverview clears dismissed entry");
  });

  it("extracts scannable convoy task titles, prioritizes active/failed rows, and bounds expansion state", () => {
    const zhPlanTitle = "GoPanel \u6536\u53e3";
    const zhRawTitle = "  gp-agent\n\u8de8\u5e73\u53f0\u6536\u53e3  ";
    const zhCleanTitle = "gp-agent \u8de8\u5e73\u53f0\u6536\u53e3";
    const zhMemberPrompt =
      "\u5728\u4ed3\u5e93 /Users/dev/code/hoxi/gopanel \u4e2d\u5b8c\u6210\u5b98\u7f51\u4f1a\u5458\u76d1\u63a7\u6a21\u5757\u7684\u672a\u6536\u53e3\u90e8\u5206\u3002\u6539\u52a8\u524d\u52a1\u5fc5\u9605\u8bfb AGENTS.md";
    const zhMemberClean = "\u5b98\u7f51\u4f1a\u5458\u76d1\u63a7\u6a21\u5757\u7684\u672a\u6536\u53e3\u90e8\u5206";
    const withTitles = parseSubtaskPlanBlock(
      JSON.stringify({
        title: zhPlanTitle,
        tasks: [
          { id: "task-1", title: zhRawTitle, prompt: "Detailed instructions" },
          { id: "task-2", prompt: zhMemberPrompt },
        ],
      })
    );
    assertDeepEqual(withTitles, {
      title: zhPlanTitle,
      concurrency: 3,
      tasks: [
        { id: "task-1", title: zhCleanTitle, prompt: "Detailed instructions" },
        { id: "task-2", prompt: zhMemberPrompt },
      ],
    });

    const explicitTitle = "\u4f1a\u5458\u76d1\u63a7\u6a21\u5757";
    assertEqual(
      formatConvoyTaskTitle({ id: "t1", title: explicitTitle, prompt: "Long prompt" }),
      explicitTitle
    );
    assertEqual(
      formatConvoyTaskTitle({
        id: "task-5",
        prompt:
          "\u5728\u4ed3\u5e93 /Users/dev/code/hoxi/gopanel \u4e2d\u5b8c\u6210 gp-agent\u3001gpc \u4e0e Wails \u684c\u9762\u58f3\u5c42\u7684\u8de8\u5e73\u53f0\u672a\u6536\u53e3\u9879\u3002\u6539\u52a8\u524d\u52a1\u5fc5\u9605\u8bfb AGENTS.md \u4e0e docs/desktop.md",
      }),
      "gp-agent\u3001gpc \u4e0e Wails \u684c\u9762\u58f3\u5c42\u7684\u8de8\u5e73\u53f0\u672a\u6536\u53e3\u9879"
    );
    assertEqual(
      formatConvoyTaskTitle({
        id: "task-6",
        prompt:
          "\u5728\u9644\u5c5e\u5de5\u4f5c\u533a /Users/dev/code/hoxi/gopanel/site/themes/panel \u4e2d\u5b8c\u6210\u5b98\u7f51\u4f1a\u5458\u76d1\u63a7\u6a21\u5757\u7684\u672a\u6536\u53e3\u90e8\u5206\u3002\u6ce8\u610f\uff1asite/themes/panel \u662f\u72ec\u7acb\u5185\u5d4c Git \u4ed3\u5e93",
      }),
      zhMemberClean
    );
    assertEqual(
      formatConvoyTaskTitle({
        id: "task-8",
        prompt:
          "\u5728\u4ed3\u5e93 /Users/dev/code/hoxi/gopanel \u4e2d\u5b8c\u6210\u300cAI \u5b89\u5168\u76d1\u6d4b\u4e2d\u5fc3\u300d\u4e0e\u300c\u5b9a\u65f6\u5b89\u5168\u4f53\u68c0\u300d\u7684\u672a\u5b8c\u6210\u95ed\u73af\uff08\u53c2\u8003 docs/ai/security-monitoring-development-prompt.md\uff09\u3002\u6539\u52a8\u524d\u52a1\u5fc5\u9605\u8bfb AGENTS.md",
      }),
      "\u300cAI \u5b89\u5168\u76d1\u6d4b\u4e2d\u5fc3\u300d\u4e0e\u300c\u5b9a\u65f6\u5b89\u5168\u4f53\u68c0\u300d\u7684\u672a\u5b8c\u6210\u95ed\u73af"
    );
    assertEqual(
      formatConvoyTaskTitle({
        id: "task-en",
        prompt: "In workspace /Users/dev/code/hoxi, fix auth refresh race. Before editing read AGENTS.md.",
      }),
      "fix auth refresh race"
    );
    assertEqual(
      formatConvoyTaskTitle({
        id: "task-en-colon",
        prompt: "In repository `/Users/dev/code/hoxi`: fix SSE reconnect leak. Run tests.",
      }),
      "fix SSE reconnect leak"
    );
    assertEqual(
      formatConvoyTaskTitle({
        id: "task-zh-colon",
        prompt: "\u5728\u4ed3\u5e93 /Users/dev/code/hoxi/gopanel \u4e2d\u5b8c\u6210\uff1a\u4f1a\u5458\u76d1\u63a7\u6a21\u5757\u3002",
      }),
      explicitTitle
    );

    const sorted = sortConvoyTasksForMonitor([
      { id: "q1", prompt: "p", status: "queued" },
      { id: "s1", prompt: "p", status: "succeeded" },
      { id: "r1", prompt: "p", status: "running" },
      { id: "b1", prompt: "p", status: "blocked" },
      { id: "f1", prompt: "p", status: "failed" },
      { id: "c1", prompt: "p", status: "cancelled" },
      { id: "r2", prompt: "p", status: "running" },
    ]);
    assertDeepEqual(
      sorted.map((item) => item.id),
      ["r1", "r2", "f1", "b1", "q1", "s1", "c1"]
    );
    assertDeepEqual(summarizeConvoyPlanCounts(sorted), {
      total: 7,
      running: 2,
      queued: 1,
      succeeded: 1,
      failed: 1,
      blocked: 1,
      cancelled: 1,
      attention: 2,
    });

    assertEqual(formatConvoyElapsed(undefined, undefined, 5000), "");
    assertEqual(formatConvoyElapsed(1000, 46000), "45s");
    assertEqual(formatConvoyElapsed(0, 125000), "");
    assertEqual(formatConvoyElapsed(1000, 126000), "2m 5s");
    assertEqual(formatConvoyElapsed(1000, 3901000), "1h 05m");

    const rowKey = "live:plan_test:task-1";
    assertEqual(isSubtaskRowExpanded(rowKey), false);
    toggleSubtaskRowExpanded(rowKey);
    assertEqual(isSubtaskRowExpanded(rowKey), true);
    setSubtaskRowsExpanded([rowKey, "live:plan_test:task-2"], false);
    assertEqual(isSubtaskRowExpanded(rowKey), false);
    assertEqual(isSubtaskRowExpanded("live:plan_test:task-2"), false);

    assertEqual(isConvoyPlanSettled({ status: "running" }), false);
    assertEqual(isConvoyPlanSettled({ status: "succeeded", finalizeStatus: "pending" }), false);
    assertEqual(isConvoyPlanSettled({ status: "failed", finalizeStatus: "pending" }), false);
    assertEqual(isConvoyPlanSettled({ status: "succeeded", finalizeStatus: "dispatched" }), true);
    assertEqual(isConvoyPlanSettled({ status: "cancelled", finalizeStatus: "skipped" }), true);
    assertEqual(isConvoyPlanSettled({ status: "succeeded" }), true);

    const cachedPlan = convoyPlan({
      id: "plan_cached_finalize",
      parentSessionID: "ses_parent_cache",
      status: "succeeded",
      finalizeStatus: "dispatched",
      mergedAt: 42,
      tasks: [{ id: "t1", prompt: "done", status: "succeeded" }],
    });
    recordSessionConvoyPlan("ses_parent_cache", cachedPlan);
    assertEqual(getCachedConvoyPlan("plan_cached_finalize")?.finalizeStatus, "dispatched");
    assertEqual(getCachedConvoyPlan("plan_cached_finalize")?.mergedAt, 42);
  });

  it("propagates explicit directory and targetPaths from /subtask and spawnBackgroundSubtask", async () => {
    assertDeepEqual(
      parseSubtasksCommand("/subtask --dir modules/team/apps/editor update entry.txt"),
      {
        kind: "spawn",
        prompt: "update entry.txt",
        directory: "modules/team/apps/editor",
      }
    );
    assertDeepEqual(
      parseSubtasksCommand(
        '/subtask --dir="packages/my app" --target modules/team/apps/editor/entry.txt,README.md --path docs/guide.md fix header'
      ),
      {
        kind: "spawn",
        prompt: "fix header",
        directory: "packages/my app",
        targetPaths: ["modules/team/apps/editor/entry.txt", "README.md", "docs/guide.md"],
      }
    );
    assertDeepEqual(
      parseSubtasksCommand("/subtask --dir client -- --literal-flag prompt"),
      {
        kind: "spawn",
        prompt: "--literal-flag prompt",
        directory: "client",
      }
    );
    assertDeepEqual(parseSubtasksCommand("/subtask --dir client"), { kind: "usage" });
    assertDeepEqual(parseSubtasksCommand("/subtask --target"), { kind: "usage" });

    assertDeepEqual(
      parseConvoyTargetPaths("client/README.md, server/README.md\nclient/README.md；docs/a.md"),
      ["client/README.md", "server/README.md", "docs/a.md"]
    );
    assertEqual(formatConvoyTargetPaths(["client/README.md", "server/README.md"]), "client/README.md, server/README.md");
    assertEqual(formatConvoyScopeSummary("client", ["client/README.md"]), "client · client/README.md");
    assertEqual(formatConvoyScopeSummary("", ""), "");

    const propose = buildProposeSubtasksPrompt("Update nested repo");
    assertTrue(propose.includes('"targetPaths"'), "propose prompt must document targetPaths");
    assertTrue(propose.includes('"directory"'), "propose prompt must document directory");

    const originalFetch = globalThis.fetch;
    const sentBodies: Array<Record<string, unknown>> = [];
    globalThis.fetch = (async (_input: RequestInfo | URL, init?: RequestInit) => {
      if (init?.body && typeof init.body === "string") {
        sentBodies.push(JSON.parse(init.body));
      }
      return Response.json(
        convoyPlan({
          id: `plan_spawn_${sentBodies.length}`,
          parentSessionID: "ses_spawn_parent",
          status: "running",
          tasks: [{ id: "subtask-1", prompt: "ok", status: "queued" }],
        })
      );
    }) as typeof fetch;

    try {
      await spawnBackgroundSubtask(
        "Update nested editor entry",
        "ses_spawn_parent",
        "/repo",
        null,
        {
          directory: "modules/team/apps/editor",
          targetPaths: ["modules/team/apps/editor/entry.txt"],
        }
      );
      await spawnBackgroundSubtask(
        "--target modules/team/apps/editor/entry.txt Update nested editor entry",
        "ses_spawn_parent",
        "/repo"
      );
      assertEqual(sentBodies.length, 2);
      const firstTasks = sentBodies[0].tasks as Array<Record<string, unknown>>;
      assertEqual(firstTasks[0].directory, "modules/team/apps/editor");
      assertDeepEqual(firstTasks[0].targetPaths, ["modules/team/apps/editor/entry.txt"]);
      const secondTasks = sentBodies[1].tasks as Array<Record<string, unknown>>;
      assertEqual(secondTasks[0].prompt, "Update nested editor entry");
      assertDeepEqual(secondTasks[0].targetPaths, ["modules/team/apps/editor/entry.txt"]);
    } finally {
      globalThis.fetch = originalFetch;
    }
  });

  it("distinguishes inline subtask plan card keys across different targetPaths and message blocks", () => {
    const clientPlan = parseSubtaskPlanBlock(
      JSON.stringify({
        title: "Docs update",
        concurrency: 2,
        tasks: [
          {
            id: "task-1",
            prompt: "Update README instructions",
            targetPaths: ["client/README.md"],
          },
        ],
      })
    )!;
    const serverPlan = parseSubtaskPlanBlock(
      JSON.stringify({
        title: "Docs update",
        concurrency: 2,
        tasks: [
          {
            id: "task-1",
            prompt: "Update README instructions",
            targetPaths: ["server/README.md"],
          },
        ],
      })
    )!;

    const keyClient = computeSubtaskPlanCardKey(clientPlan, "ses_same");
    const keyServer = computeSubtaskPlanCardKey(serverPlan, "ses_same");
    assertTrue(
      keyClient !== keyServer,
      "cards with different targetPaths must never share a binding key"
    );

    const keyMsg1 = computeSubtaskPlanCardKey(clientPlan, "ses_same", "msg_1:prt_1:b1");
    const keyMsg2 = computeSubtaskPlanCardKey(clientPlan, "ses_same", "msg_2:prt_2:b1");
    assertTrue(
      keyMsg1 !== keyMsg2,
      "identical cards in different message blocks must receive distinct binding keys"
    );

    bindInlineConvoyPlan(keyClient, "plan_client_1");
    try {
      assertEqual(getBoundInlineConvoyPlanID(keyClient), "plan_client_1");
      assertEqual(getBoundInlineConvoyPlanID(keyServer), undefined);
      assertEqual(getBoundInlineConvoyPlanID(keyMsg2), undefined);
      assertEqual(
        computeLegacySubtaskPlanCardKey(clientPlan, "ses_same"),
        computeLegacySubtaskPlanCardKey(serverPlan, "ses_same")
      );
    } finally {
      clearBoundInlineConvoyPlan(keyClient);
    }
  });

  it("preserves Windows drive/UNC backslashes, comma-containing targetPaths, and errors cleanly above 64 targets", async () => {
    assertDeepEqual(
      parseSubtasksCommand(
        '/subtask --dir "C:\\My Project\\editor" --target "C:\\My Project\\editor\\src\\main.ts" fix layout'
      ),
      {
        kind: "spawn",
        prompt: "fix layout",
        directory: "C:\\My Project\\editor",
        targetPaths: ["C:\\My Project\\editor\\src\\main.ts"],
      }
    );
    assertDeepEqual(
      parseSubtasksCommand(
        '/subtask --dir="\\\\server\\share\\My Project\\editor" --target="\\\\server\\share\\My Project\\editor\\entry.txt" fix unc'
      ),
      {
        kind: "spawn",
        prompt: "fix unc",
        directory: "\\\\server\\share\\My Project\\editor",
        targetPaths: ["\\\\server\\share\\My Project\\editor\\entry.txt"],
      }
    );
    assertDeepEqual(
      parseSubtasksCommand(
        '/subtask --dir "C:\\My Project\\\\" --target "apps/report,archive/src/index.ts" fix comma'
      ),
      {
        kind: "spawn",
        prompt: "fix comma",
        directory: "C:\\My Project\\",
        targetPaths: ["apps/report,archive/src/index.ts"],
      }
    );

    const commaPaths = ["apps/report,archive/src/index.ts", "C:\\My Project\\a,b\\file.ts", "README.md"];
    const formatted = formatConvoyTargetPaths(commaPaths);
    assertDeepEqual(parseConvoyTargetPathsDetailed(formatted), {
      paths: commaPaths,
      exceededLimit: false,
      unclosedQuote: false,
    });
    assertDeepEqual(
      buildConvoyTaskSpecs([
        {
          id: "task-1",
          title: "Keep commas",
          prompt: "Edit file",
          agent: "",
          depends: "",
          directory: "",
          targetPaths: ["apps/report,archive/src/index.ts"],
          targetPathsDirty: false,
        },
      ]),
      {
        specs: [
          {
            id: "task-1",
            title: "Keep commas",
            prompt: "Edit file",
            targetPaths: ["apps/report,archive/src/index.ts"],
          },
        ],
      }
    );

    const overLimit = Array.from({ length: MAX_CONVOY_TARGET_PATHS + 1 }, (_, i) => `src/file-${i}.ts`);
    assertEqual(parseConvoyTargetPathsDetailed(overLimit.join(", ")).exceededLimit, true);
    assertEqual(parseConvoyTargetPathsDetailed(overLimit.join(", ")).paths.length, 65);
    assertDeepEqual(
      parseSubtasksCommand(`/subtask --target ${overLimit.join(",")} run check`),
      { kind: "too-many-targets", max: MAX_CONVOY_TARGET_PATHS }
    );
    const parsedOver = parseSubtaskPlanBlock(
      JSON.stringify({
        title: "Too many",
        tasks: [{ id: "task-1", prompt: "Check", targetPaths: overLimit }],
      })
    )!;
    assertEqual(parsedOver.tasks[0].targetPaths?.length, 65);
    assertDeepEqual(
      buildConvoyTaskSpecs([
        {
          id: "task-1",
          title: "",
          prompt: "Check",
          agent: "",
          depends: "",
          directory: "",
          targetPaths: overLimit,
          targetPathsDirty: false,
        },
      ]),
      { error: "too-many-targets" }
    );

    let spawnErr = "";
    try {
      await spawnBackgroundSubtask("Check", "ses_over", "/repo", null, { targetPaths: overLimit });
    } catch (err) {
      spawnErr = err instanceof Error ? err.message : String(err);
    }
    assertTrue(spawnErr.includes("64"), "spawnBackgroundSubtask rejects >64 targets instead of truncating");
  });
});
