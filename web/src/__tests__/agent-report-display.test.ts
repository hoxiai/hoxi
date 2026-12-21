// web/src/__tests__/agent-report-display.test.ts
import { resolveAgentReportView } from "../components/timeline/agent-report-display";
import {
  computeActivityStepSummary,
  createPrefixCache,
  summarizeStepTarget,
} from "../components/timeline/context-activity-summary";
import { isAttentionToolPart } from "../components/timeline/context-activity-parts";
import {
  extractDescription,
  formatToolDisplayName,
  kiloToolIconName,
} from "../components/timeline/tool-card-helpers";
import { resolveCollapsedToolErrorBadge } from "../components/timeline/ToolOutputView";
import { dictionaries, setLocale } from "../i18n";
import type { ToolPart, ToolState } from "../services/sse-types";
import { assertEqual, assertTrue, describe, it } from "./test-harness";

function reportPart(state: Partial<ToolState>, id = "prt_report_1"): ToolPart {
  return {
    id,
    sessionID: "ses_report",
    messageID: "msg_report",
    callID: `call_${id}`,
    type: "tool",
    tool: "agent_report",
    state: {
      status: "completed",
      input: {},
      output: "",
      title: "",
      metadata: {},
      time: { start: 1000, end: 1001 },
      ...state,
    } as ToolState,
  };
}

describe("agent_report classification and display", () => {
  it("parses legacy persisted background task agent_report into scannable summary without log leak", () => {
    setLocale("zh-CN");
    const zh = dictionaries["zh-CN"].toolCard;
    const legacyOk = reportPart({
      input: { sender: "e8ee1879-66f6-4bf6-9feb-bd47c729070f/task-38" },
      output:
        'Task id "e8ee1879-66f6-4bf6-9feb-bd47c729070f/task-38" finished with result:\nDuration: 8.1s\nCommand exited with code 0.\n\nCommand output:\n✓ 124 tests passed\n\nLog: file:///Users/test/.gemini/antigravity-cli/brain/e8ee1879/.system_generated/tasks/task-38.log',
    });

    const view = resolveAgentReportView(legacyOk);
    assertEqual(view.kind, "background_task");
    assertEqual(view.icon, "console");
    assertEqual(view.action, zh.actionBackgroundTaskDone);
    assertEqual(view.summary, "✓ 124 tests passed");
    assertEqual(view.sourceLabel, "task-38");
    assertEqual(view.body, "✓ 124 tests passed");
    assertEqual(view.exitCode, 0);
    assertEqual(view.isFailure, false);
    assertEqual(formatToolDisplayName(legacyOk.tool, legacyOk), zh.actionBackgroundTaskDone);
    assertEqual(kiloToolIconName(legacyOk.tool, legacyOk), "console");
    assertEqual(extractDescription(legacyOk), "✓ 124 tests passed");
    assertEqual(summarizeStepTarget(legacyOk), "✓ 124 tests passed");
    assertEqual(resolveCollapsedToolErrorBadge(legacyOk, view.exitCode), "");

    // Legacy background task with no command output falls back to short task label instead of empty string.
    const legacyQuiet = reportPart({
      input: { sender: "conv-1/task-12" },
      output: 'Task id "conv-1/task-12" finished with result:\nCommand exited with code 0.',
    });
    const quietView = resolveAgentReportView(legacyQuiet);
    assertEqual(quietView.kind, "background_task");
    assertEqual(quietView.summary, "task-12");
    assertEqual(quietView.sourceLabel, "task-12");

    // Truncated Antigravity background failure preserves exitCode and strips internal brain paths.
    const legacyTruncatedFail = reportPart({
      input: { sender: "conv-1/task-203" },
      output:
        'Task id "conv-1/task-203" finished with result:\nThe tool\'s output was truncated due to being too long. You can find the full output in a file at file:///Users/test/.gemini/antigravity-cli/brain/conv-1/.system_generated/steps/203/output.txt.\n\nHere is a preview with the middle of the output truncated:\nDuration: 2m8s\nCommand exited with code 1.\n\nCommand output:\nFAIL internal/runner\n\nLog: file:///Users/test/.gemini/antigravity-cli/brain/conv-1/.system_generated/tasks/task-203.log',
    });
    const truncView = resolveAgentReportView(legacyTruncatedFail);
    assertEqual(truncView.kind, "background_task");
    assertEqual(truncView.exitCode, 1);
    assertEqual(truncView.isFailure, true);
    assertEqual(truncView.summary, "FAIL internal/runner");
    assertTrue(!truncView.body.includes(".system_generated/"), "truncated body must not leak internal brain paths");
  });

  it("surfaces failure state, exit badge, and attention flag for non-zero background task reports", () => {
    setLocale("en-US");
    const en = dictionaries["en-US"].toolCard;
    const failed = reportPart({
      title: "FAIL src/app.test.ts",
      input: { sender: "conv-1/task-99" },
      output: "Command exited with code 1.\n\nCommand output:\nFAIL src/app.test.ts",
      metadata: { eventKind: "background_task", taskId: "conv-1/task-99", exitCode: 1 },
    });

    const view = resolveAgentReportView(failed);
    assertEqual(view.kind, "background_task");
    assertEqual(view.action, en.actionBackgroundTaskFailed);
    assertEqual(view.exitCode, 1);
    assertEqual(view.isFailure, true);
    assertEqual(resolveCollapsedToolErrorBadge(failed, view.exitCode), "exit 1");
    assertTrue(isAttentionToolPart(failed), "failed background agent_report must trigger attention");
    setLocale("zh-CN");
  });

  it("classifies subagent replies, schedule triggers, and generic system notices cleanly", () => {
    setLocale("zh-CN");
    const zh = dictionaries["zh-CN"].toolCard;

    const sub = reportPart({
      title: "Billing Auditor",
      input: { sender: "77777777-7777-7777-7777-777777777777" },
      output: "Finished auditing billing.\nNo regressions found.",
      metadata: {
        eventKind: "subagent_report",
        sessionId: "ses_child_billing",
        subagentTitle: "Billing Auditor",
      },
    });
    const subView = resolveAgentReportView(sub);
    assertEqual(subView.kind, "subagent_report");
    assertEqual(subView.icon, "task");
    assertEqual(subView.action, zh.actionSubagentReport);
    assertEqual(subView.summary, "Billing Auditor · Finished auditing billing.");
    assertEqual(subView.childSessionID, "ses_child_billing");
    assertEqual(kiloToolIconName(sub.tool, sub), "task");

    const sched = reportPart({
      input: { sender: "conv-1/timer-1" },
      output: "[Timer] Check CI pipeline status",
      metadata: { eventKind: "schedule", sender: "conv-1/timer-1" },
    });
    const schedView = resolveAgentReportView(sched);
    assertEqual(schedView.kind, "schedule");
    assertEqual(schedView.icon, "history");
    assertEqual(schedView.action, zh.actionScheduleNotice);
    assertEqual(schedView.summary, "Check CI pipeline status");

    const sys = reportPart({
      input: { sender: "system" },
      output: "[Notice] Workspace context refreshed",
      metadata: { eventKind: "system_notice", sender: "system" },
    });
    const sysView = resolveAgentReportView(sys);
    assertEqual(sysView.kind, "system_notice");
    assertEqual(sysView.icon, "comment");
    assertEqual(sysView.action, zh.actionSystemMessage);
    assertEqual(sysView.summary, "Workspace context refreshed");
    assertEqual(sysView.sourceLabel, "");
    assertEqual(kiloToolIconName("agent_report"), "comment");
  });

  it("excludes agent_report events from toolCount while tracking systemEvents and attention failures", () => {
    const shell: ToolPart = {
      id: "prt_shell_1",
      sessionID: "ses_report",
      messageID: "msg_report",
      callID: "call_shell_1",
      type: "tool",
      tool: "bash",
      state: {
        status: "completed",
        input: { command: "npm test" },
        output: "ok",
        title: "Run unit tests",
        metadata: { exitCode: 0 },
        time: { start: 100, end: 200 },
      },
    };
    const okEvent = reportPart(
      {
        input: { sender: "system" },
        output: "Background check completed",
        metadata: { eventKind: "system_notice" },
      },
      "prt_report_ok"
    );
    const failedEvent = reportPart(
      {
        input: { sender: "conv-1/task-9" },
        output: "Command exited with code 2.",
        metadata: { eventKind: "background_task", taskId: "conv-1/task-9", exitCode: 2 },
      },
      "prt_report_fail"
    );

    const summary = computeActivityStepSummary(
      [shell, okEvent, failedEvent],
      100,
      { current: createPrefixCache() }
    );
    assertEqual(summary.stats.toolCount, 1, "agent_report events must not inflate executed step count");
    assertEqual(summary.stats.systemEvents, 2);
    assertEqual(summary.attentionTools.length, 1);
    assertEqual(summary.attentionTools[0].id, "prt_report_fail");
  });
});
