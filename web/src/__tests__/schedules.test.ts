// web/src/__tests__/schedules.test.ts
import {
  buildScheduleExecutionSpec,
  buildScheduleTriggerSpec,
  formatScheduleTrigger,
  scheduleNeedsAttention,
} from "../components/schedules/schedule-helpers";
import { isDestructivePermissionRequest } from "../policy/permission-policy.js";
import { explainPermissionRequest } from "../policy/approval-reason.js";
import type { ScheduleItem } from "../store/workspace";
import { assertEqual, assertTrue, describe, it } from "./test-harness";

describe("scheduled tasks helpers & approval policy mirror", () => {
  it("formats cron and interval triggers concisely", () => {
    assertEqual(formatScheduleTrigger({ kind: "cron", cron: "0 9 * * 1-5" }), "0 9 * * 1-5");
    assertEqual(formatScheduleTrigger({ kind: "interval", intervalMinutes: 30 }), "30m");
    assertEqual(formatScheduleTrigger({ kind: "interval", intervalMinutes: 120 }), "2h");
  });

  it("identifies schedules requiring user attention", () => {
    const base: ScheduleItem = {
      id: "sch_1",
      name: "PR Check",
      enabled: true,
      directory: "/repo",
      trigger: { kind: "cron", cron: "0 9 * * *" },
      execution: { mode: "plan", sandboxMode: "local" },
      prompt: "Check PRs",
      injectLastSummary: true,
      notifyOn: "alert_or_error",
      maxConsecutiveFails: 3,
      createdAt: 1,
      updatedAt: 1,
    };
    assertEqual(scheduleNeedsAttention({ ...base, lastOutcome: "ok", alertUnseen: false }), false);
    assertTrue(scheduleNeedsAttention({ ...base, lastOutcome: "alert", alertUnseen: true }));
    assertTrue(scheduleNeedsAttention({ ...base, lastOutcome: "error", alertUnseen: false }));
    assertTrue(scheduleNeedsAttention({ ...base, lastOutcome: "blocked", alertUnseen: false }));
  });

  it("treats hoxi_schedule list as routine and mutations as destructive requiring desktop approval", () => {
    assertEqual(
      isDestructivePermissionRequest({
        permission: "tool",
        patterns: ["hoxi_schedule"],
        metadata: { tool: "hoxi_schedule", args: JSON.stringify({ action: "list" }) },
      }),
      false
    );
    assertTrue(
      isDestructivePermissionRequest({
        permission: "hoxi_schedule",
        patterns: ["hoxi_schedule create: Daily Check"],
        metadata: { tool: "hoxi_schedule", action: "create", args: JSON.stringify({ action: "create" }) },
      })
    );
    const reason = explainPermissionRequest({
      permission: "hoxi_schedule",
      patterns: ["hoxi_schedule create: Daily Check"],
      metadata: { tool: "hoxi_schedule", action: "create" },
    });
    assertEqual(reason.severity, "danger");
    assertEqual(reason.detail, "hoxi_schedule");
  });

  it("preserves trigger.timezone and execution runtime/variant/timeoutSeconds when editing existing schedules", () => {
    const cronTrig = buildScheduleTriggerSpec({
      kind: "cron",
      cron: " 0 8 * * 1-5 ",
      intervalMinutes: 30,
      misfire: "coalesce",
      existing: { kind: "cron", cron: "0 9 * * *", timezone: "America/New_York", misfire: "skip" },
    });
    assertEqual(cronTrig.kind, "cron");
    assertEqual(cronTrig.cron, "0 8 * * 1-5");
    assertEqual(cronTrig.timezone, "America/New_York");
    assertEqual(cronTrig.misfire, "coalesce");

    const intervalTrig = buildScheduleTriggerSpec({
      kind: "interval",
      cron: "",
      intervalMinutes: 45,
      misfire: "skip",
      existing: { kind: "cron", cron: "0 9 * * *", timezone: "Asia/Shanghai" },
    });
    assertEqual(intervalTrig.kind, "interval");
    assertEqual(intervalTrig.intervalMinutes, 45);
    assertEqual(intervalTrig.timezone, "Asia/Shanghai");

    const newTrig = buildScheduleTriggerSpec({
      kind: "cron",
      cron: "0 9 * * *",
      intervalMinutes: 30,
      misfire: "skip",
      existing: null,
    });
    assertEqual(newTrig.timezone, undefined);

    const editedExec = buildScheduleExecutionSpec({
      isBound: false,
      mode: "plan",
      sandboxMode: "worktree",
      commandSandbox: true,
      providerID: "anthropic",
      modelID: "claude-sonnet-4-6",
      existing: {
        mode: "build",
        sandboxMode: "local",
        runtime: "claude-code",
        variant: "high",
        timeoutSeconds: 900,
      },
    });
    assertEqual(editedExec.mode, "plan");
    assertEqual(editedExec.sandboxMode, "worktree");
    assertEqual(editedExec.commandSandbox, true);
    assertEqual(editedExec.runtime, "claude-code");
    assertEqual(editedExec.variant, "high");
    assertEqual(editedExec.timeoutSeconds, 900);

    const freshExec = buildScheduleExecutionSpec({
      isBound: true,
      mode: "build",
      sandboxMode: "local",
      commandSandbox: false,
      providerID: "openai",
      modelID: "gpt-5",
      existing: null,
    });
    assertEqual(freshExec.mode, "");
    assertEqual(freshExec.runtime, "native");
    assertEqual(freshExec.variant, undefined);
    assertEqual(freshExec.timeoutSeconds, undefined);
  });
});
