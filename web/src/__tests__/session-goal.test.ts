import type { MessageTurn } from "../store/workspace";
import { assertDeepEqual, assertEqual, assertTrue, describe, it } from "./test-harness";
import {
  collectTurnEvidence,
  decideGoalTurn,
  GOAL_MAX_CONTINUATIONS,
  GOAL_MAX_CONTINUATIONS_LIMIT,
  GOAL_MAX_OBJECTIVE_LENGTH,
  parseGoalCommand,
  resolveGoalMaxContinuations,
  restoreStoredGoals,
} from "../store/session-goal-state";
import {
  isPureLocalSlashCommand,
  parseComposerControlCommand,
  recordWorkspaceCommandNames,
} from "../store/session-goal";

function assistantTurn(parts: MessageTurn["parts"], error?: unknown, finish?: string): MessageTurn {
  return {
    info: { id: "msg", sessionID: "ses", role: "assistant", time: { created: 0, completed: 1 }, error, ...(finish ? { finish } : {}) } as never,
    parts,
  };
}

function userTurn(): MessageTurn {
  return { info: { id: "usr", sessionID: "ses", role: "user", time: { created: 0 } } as never, parts: [] };
}

function toolPart(tool: string, status: "completed" | "pending", input: Record<string, unknown>): MessageTurn["parts"][number] {
  const state = status === "completed"
    ? { status, input, output: "ok", title: tool, metadata: {}, time: { start: 0, end: 1 } }
    : { status, input, raw: "", title: tool };
  return { id: `prt_${tool}_${status}`, sessionID: "ses", messageID: "msg", type: "tool", callID: "c", tool, state } as never;
}

function textPart(text: string): MessageTurn["parts"][number] {
  return { id: "prt_text", sessionID: "ses", messageID: "msg", type: "text", text } as never;
}

describe("session goal command parsing", () => {
  it("recognises the goal commands and leaves ordinary text alone", () => {
    assertDeepEqual(parseGoalCommand("/goal"), { kind: "status" });
    assertDeepEqual(parseGoalCommand("  /goal  Fix the login flow "), { kind: "set", objective: "Fix the login flow" });
    assertDeepEqual(parseGoalCommand("/GOAL pause"), { kind: "pause" });
    assertDeepEqual(parseGoalCommand("/goal Resume"), { kind: "resume" });
    assertDeepEqual(parseGoalCommand("/goal clear"), { kind: "clear" });
    assertEqual(parseGoalCommand("/goalie plan"), null, "prefix of another word is not a goal");
    assertEqual(parseGoalCommand("/goal:command x"), null, "custom /goal:command must not be captured");
    assertEqual(parseGoalCommand("please /goal fix"), null, "only a leading command counts");
  });

  it("rejects objectives over the length limit", () => {
    const long = "x".repeat(GOAL_MAX_OBJECTIVE_LENGTH + 1);
    assertDeepEqual(parseGoalCommand(`/goal ${long}`), { kind: "invalid", error: "objective-too-long" });
  });

  it("parses optional --max continuation budget and rejects invalid values", () => {
    assertDeepEqual(parseGoalCommand("/goal --max 50 Keep driving Gemini"), {
      kind: "set",
      objective: "Keep driving Gemini",
      maxContinuations: 50,
    });
    assertDeepEqual(parseGoalCommand("/goal --max=100 Run multi-round workflow"), {
      kind: "set",
      objective: "Run multi-round workflow",
      maxContinuations: 100,
    });
    assertDeepEqual(parseGoalCommand("/goal --max 0 Nope"), { kind: "invalid", error: "invalid-max" });
    assertDeepEqual(parseGoalCommand(`/goal --max ${GOAL_MAX_CONTINUATIONS_LIMIT + 1} Nope`), {
      kind: "invalid",
      error: "invalid-max",
    });
    assertDeepEqual(parseGoalCommand("/goal --max abc Nope"), { kind: "invalid", error: "invalid-max" });
    assertDeepEqual(parseGoalCommand("/goal --max 10"), { kind: "invalid", error: "invalid-max" });
    assertDeepEqual(parseGoalCommand("/goal --max"), { kind: "invalid", error: "invalid-max" });
  });

  it("keeps folder references when switching mode and ignores commands in prose", () => {
    const folders = "Referenced folders:\n- `src/` (workspace folder)\n- `/other` (external folder outside workspace)";
    const reviews = "Please address the following inline code review comments:\n- `api.go:12`: check nil";
    for (const prefix of [folders, `${reviews}\n\n${folders}`]) {
      assertDeepEqual(parseComposerControlCommand(`${prefix}\n\n/plan inspect directory`), {
        kind: "mode", mode: "plan", prompt: `${prefix}\n\ninspect directory`,
      });
    }
    assertDeepEqual(parseComposerControlCommand(`${folders}\n\n/build`), {
      kind: "mode", mode: "build", prompt: folders,
    });
    assertEqual(parseComposerControlCommand(`${folders}\n\nregular text\n\n/build do not run`), null);
    assertEqual(parseComposerControlCommand("Referenced folders:\n- ordinary text\n\n/build ignore"), null);
    assertEqual(parseComposerControlCommand(`${folders}\n\n/undo`), null);
    recordWorkspaceCommandNames("/folder-custom", ["plan"]);
    assertEqual(parseComposerControlCommand(`${folders}\n\n/plan inspect`, "/folder-custom"), null);
    recordWorkspaceCommandNames("/folder-custom", []);
  });

  it("parses local composer control commands without capturing custom command prefixes", () => {
    assertDeepEqual(parseComposerControlCommand("/new"), { kind: "new" });
    assertDeepEqual(parseComposerControlCommand("  /clear  "), { kind: "new" });
    assertDeepEqual(parseComposerControlCommand("/diff"), { kind: "diff" });
    assertDeepEqual(parseComposerControlCommand("/undo"), { kind: "undo" });
    assertDeepEqual(parseComposerControlCommand("/btw"), { kind: "btw", question: "" });
    assertDeepEqual(parseComposerControlCommand("  /BTW  why no cache?  "), {
      kind: "btw",
      question: "why no cache?",
    });
    assertDeepEqual(parseComposerControlCommand("/plan"), { kind: "mode", mode: "plan", prompt: "" });
    assertDeepEqual(parseComposerControlCommand("/PLAN  Design auth boundary "), {
      kind: "mode",
      mode: "plan",
      prompt: "Design auth boundary",
    });
    assertDeepEqual(parseComposerControlCommand("/build Implement handler"), {
      kind: "mode",
      mode: "build",
      prompt: "Implement handler",
    });
    assertEqual(parseComposerControlCommand("/new-feature x"), null);
    assertEqual(parseComposerControlCommand("/diff-audit x"), null);
    assertEqual(parseComposerControlCommand("/btw-extra x"), null);
    assertEqual(parseComposerControlCommand("/planner x"), null);
    assertEqual(parseComposerControlCommand("please /new"), null);

    // Inline code review header followed by /plan switches mode and preserves review header
    const withReviews =
      "Please address the following inline code review comments:\n- `api.go:12`: check nil\n\n/plan propose fix";
    assertDeepEqual(parseComposerControlCommand(withReviews), {
      kind: "mode",
      mode: "plan",
      prompt: "Please address the following inline code review comments:\n- `api.go:12`: check nil\n\npropose fix",
    });

    // Workspace custom command named `plan.md` or `btw.md` takes precedence over local shortcuts
    recordWorkspaceCommandNames("/tmp/custom-ws", ["plan", "btw"]);
    assertEqual(parseComposerControlCommand("/plan sprint", "/tmp/custom-ws"), null);
    assertEqual(isPureLocalSlashCommand("/plan", "/tmp/custom-ws"), false);
    assertEqual(parseComposerControlCommand("/btw check", "/tmp/custom-ws"), null);
    assertEqual(isPureLocalSlashCommand("/btw check", "/tmp/custom-ws"), false);
    recordWorkspaceCommandNames("/tmp/custom-ws", []);

    assertEqual(isPureLocalSlashCommand("/new"), true);
    assertEqual(isPureLocalSlashCommand("/diff"), true);
    assertEqual(isPureLocalSlashCommand("/btw"), true);
    assertEqual(isPureLocalSlashCommand("/btw why no cache?"), true);
    assertEqual(isPureLocalSlashCommand("/plan"), true);
    assertEqual(isPureLocalSlashCommand("/plan Design API"), false);
  });
});

describe("session goal turn decisions", () => {
  const working = { interrupted: false, errored: false, completedTools: 2 };

  it("continues while progress is being made", () => {
    assertDeepEqual(decideGoalTurn(working, 0), { kind: "continue" });
  });

  it("pauses when the user stopped the turn or it errored", () => {
    assertDeepEqual(decideGoalTurn({ ...working, interrupted: true }, 0), { kind: "pause", reason: "stopped" });
    assertDeepEqual(decideGoalTurn({ ...working, errored: true }, 0), { kind: "pause", reason: "error" });
  });

  it("records the agent's verdict from goal_report", () => {
    assertDeepEqual(decideGoalTurn({ ...working, report: { status: "complete", reason: "tests pass" } }, 3),
      { kind: "complete", reason: "tests pass" });
    assertDeepEqual(decideGoalTurn({ ...working, report: { status: "blocked", reason: "needs API key" } }, 3),
      { kind: "blocked", reason: "needs API key" });
  });

  it("pauses a turn with no successful action and no report", () => {
    assertDeepEqual(decideGoalTurn({ ...working, completedTools: 0 }, 0), { kind: "pause", reason: "no-progress" });
  });

  it("pauses at the continuation budget so cost cannot run away", () => {
    assertDeepEqual(decideGoalTurn(working, GOAL_MAX_CONTINUATIONS - 1), { kind: "continue" });
    assertDeepEqual(decideGoalTurn(working, GOAL_MAX_CONTINUATIONS), { kind: "pause", reason: "budget" });
    assertDeepEqual(decideGoalTurn(working, 49, 50), { kind: "continue" });
    assertDeepEqual(decideGoalTurn(working, 50, 50), { kind: "pause", reason: "budget" });
    assertEqual(resolveGoalMaxContinuations({ maxContinuations: 50 }), 50);
    assertEqual(resolveGoalMaxContinuations({ maxContinuations: 9999 }), GOAL_MAX_CONTINUATIONS);
  });
});

describe("session goal turn evidence", () => {
  it("counts completed tools and trusts only a completed goal_report from the latest assistant turn", () => {
    const turns = [
      userTurn(),
      assistantTurn([toolPart("goal_report", "completed", { status: "blocked", reason: "old" })]),
      userTurn(),
      assistantTurn([
        toolPart("bash", "completed", { command: "go test ./..." }),
        toolPart("edit", "completed", {}),
        toolPart("goal_report", "pending", { status: "complete", reason: "not yet" }),
      ]),
    ];
    const evidence = collectTurnEvidence(turns, false);
    assertEqual(evidence.completedTools, 2);
    assertEqual(evidence.report, undefined, "a pending goal_report must not count as a verdict");
    assertEqual(evidence.errored, false);
  });

  it("reads a completed goal_report and flags assistant errors", () => {
    const turns = [userTurn(), assistantTurn([toolPart("goal_report", "completed", { status: "complete", reason: "verified" })], { name: "APIError" })];
    const evidence = collectTurnEvidence(turns, true);
    assertDeepEqual(evidence.report, { status: "complete", reason: "verified" });
    assertTrue(evidence.errored, "an assistant error must be visible to the decision");
    assertTrue(evidence.interrupted);
  });

  it("returns an empty turn when there is no assistant message yet", () => {
    assertDeepEqual(collectTurnEvidence([userTurn()], false), { interrupted: false, errored: false, completedTools: 0 });
  });

  it("treats persisted aborted and interrupted finishes as stopped/errored even without local interrupt state", () => {
    const aborted = collectTurnEvidence([
      userTurn(),
      assistantTurn([toolPart("bash", "completed", {}), textPart("[[goal:complete]] premature")], undefined, "aborted"),
    ], false);
    assertTrue(aborted.interrupted, "finish=aborted must flag interrupted");
    assertDeepEqual(decideGoalTurn(aborted, 0), { kind: "pause", reason: "stopped" });

    const crashed = collectTurnEvidence([
      userTurn(),
      assistantTurn([toolPart("bash", "completed", {})], undefined, "interrupted"),
    ], false);
    assertTrue(crashed.errored, "finish=interrupted must flag errored");
    assertDeepEqual(decideGoalTurn(crashed, 0), { kind: "pause", reason: "error" });
  });

  it("aggregates every OpenCode step of the latest turn instead of only the final message", () => {
    const turns = [
      userTurn(),
      assistantTurn([toolPart("bash", "completed", { command: "go test ./..." })]),
      assistantTurn([toolPart("edit", "completed", {}), toolPart("goal_report", "completed", { status: "complete", reason: "tests pass" })]),
      assistantTurn([textPart("All done.")]),
    ];
    const evidence = collectTurnEvidence(turns, false);
    assertEqual(evidence.completedTools, 2, "tool steps before the closing text still count as progress");
    assertDeepEqual(evidence.report, { status: "complete", reason: "tests pass" });
    assertDeepEqual(decideGoalTurn(evidence, 0), { kind: "complete", reason: "tests pass" });
  });

  it("reads a runtime-neutral verdict line that ends the final reply", () => {
    const complete = collectTurnEvidence([
      userTurn(),
      assistantTurn([toolPart("bash", "completed", {}), textPart("Fixed it.\n\n`[[goal:complete]] go test ./... passes`")]),
    ], false);
    assertDeepEqual(complete.report, { status: "complete", reason: "go test ./... passes" });
    const blocked = collectTurnEvidence([userTurn(), assistantTurn([textPart("[[GOAL:blocked]] needs the staging API key")])], false);
    assertDeepEqual(blocked.report, { status: "blocked", reason: "needs the staging API key" });
  });

  it("ignores verdict lines that are not the final word of the latest turn", () => {
    const quoted = collectTurnEvidence([userTurn(), assistantTurn([textPart("I will print [[goal:complete]] later.\n[[goal:complete]] x\nStill working.")])], false);
    assertEqual(quoted.report, undefined, "a verdict followed by more text does not count");
    const thenActed = collectTurnEvidence([
      userTurn(),
      assistantTurn([textPart("[[goal:complete]] done")]),
      assistantTurn([toolPart("bash", "completed", {})]),
    ], false);
    assertEqual(thenActed.report, undefined, "a verdict followed by a tool call does not count");
    const older = collectTurnEvidence([
      userTurn(),
      assistantTurn([textPart("[[goal:complete]] old")]),
      userTurn(),
      assistantTurn([toolPart("edit", "completed", {}), textPart("Next step done.")]),
    ], false);
    assertEqual(older.report, undefined, "a verdict from an earlier turn does not count");
    assertEqual(older.completedTools, 1);
  });
});

describe("session goal persistence", () => {
  it("restores an active goal as paused after a restart", () => {
    const restored = restoreStoredGoals({
      ses_a: { objective: "Ship it", status: "active", continuations: 4, maxContinuations: 60, updatedAt: 10 },
      ses_b: { objective: "Done", status: "complete", continuations: 1, maxContinuations: 9999, updatedAt: 11 },
    });
    assertEqual(restored.ses_a.status, "paused");
    assertEqual(restored.ses_a.reason, "restart");
    assertEqual(restored.ses_a.continuations, 4);
    assertEqual(restored.ses_a.maxContinuations, 60);
    assertEqual(restored.ses_b.status, "complete", "complete goals stay complete");
    assertEqual(restored.ses_b.maxContinuations, undefined, "out-of-range maxContinuations must be discarded");
  });

  it("drops malformed entries and clamps overlong objectives", () => {
    const restored = restoreStoredGoals({
      ses_bad: "not-an-object",
      ses_empty: { objective: "   ", status: "paused" },
      ses_long: { objective: "y".repeat(GOAL_MAX_OBJECTIVE_LENGTH + 50), status: "weird", continuations: -3 },
    });
    assertEqual(Object.keys(restored).join(","), "ses_long");
    assertEqual(restored.ses_long.objective.length, GOAL_MAX_OBJECTIVE_LENGTH);
    assertEqual(restored.ses_long.status, "paused");
    assertEqual(restored.ses_long.continuations, 0);
  });

  it("returns nothing for unusable storage", () => {
    assertDeepEqual(restoreStoredGoals(null), {});
    assertDeepEqual(restoreStoredGoals("text"), {});
  });
});
