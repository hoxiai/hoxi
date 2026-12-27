// web/src/store/session-goal.ts
// Goal loop driver and the public prompt entry point. `/goal ...` composer
// commands are routed here; every other prompt goes straight to
// dispatchSessionPrompt. Goal state itself lives in session-goal-state.
import { t } from "../i18n";
import { hoxiAPI } from "../services/api";
import { parseFolderReferencesFromPrompt, splitInlineReviews } from "./folder-prompt";
import { spawnBackgroundSubtask } from "./orchestration";
import { buildProposeSubtasksPrompt, parseSubtasksCommand } from "./orchestration-parser";
import { isSessionBusy, isSessionDeleted, sessionDirectory } from "./session-query";
import { hasEditingQueuedPrompt, type PreparedComposerSubmission } from "./prompt-queue";
import { setActiveAgent, setFastMode, toggleFastMode } from "./session-ai";
import { canAppendInTurn, canRevertSession } from "./session-capabilities";
import { revertToHere } from "./session-revert";
import { startNewThreadDraft } from "./session-sandbox";
import { isSideChatBusy, openSideChat, resolveSideChatModelState, submitSideChatQuestion } from "./side-chat";
import { dispatchSessionPrompt } from "./workspace-session-messages";
import { loadSessionMessagesOnly } from "./workspace-sessions";
import { setWorkspace, workspace } from "./workspace-state";
import {
  clearSessionGoal,
  collectTurnEvidence,
  decideGoalTurn,
  GOAL_MAX_CONTINUATIONS_LIMIT,
  GOAL_MAX_OBJECTIVE_LENGTH,
  type GoalCommand,
  type SessionGoal,
  parseGoalCommand,
  pauseSessionGoal,
  resolveGoalMaxContinuations,
  sessionGoal,
  writeSessionGoal,
} from "./session-goal-state";

const advancing = new Set<string>();

// Every runtime understands a plain-text verdict; goal_report only exists where
// Hoxi's built-in goal_report tool is registered, so it is offered but never required.
const VERDICT_INSTRUCTIONS = [
  "When the objective is fully met and verified, end your final reply with this exact last line:",
  "[[goal:complete]] <one sentence on what you verified>",
  "If you are genuinely blocked and cannot proceed safely, end your final reply with this exact last line instead:",
  "[[goal:blocked]] <the concrete blocker>",
  "Otherwise do not write either line. If a goal_report tool is available you may call it instead.",
];

function startPrompt(objective: string): string {
  return [
    `Session goal: ${objective}`,
    "",
    "Work toward this objective across turns. Make concrete progress each turn and verify it.",
    ...VERDICT_INSTRUCTIONS,
  ].join("\n");
}

function continuePrompt(objective: string): string {
  return [
    `Continue working toward the session goal: ${objective}`,
    "Take the next concrete step.",
    "End your final reply with `[[goal:complete]] <what you verified>` once the objective is met and verified, or `[[goal:blocked]] <blocker>` if you cannot proceed safely; otherwise write neither (or call goal_report if available).",
  ].join("\n");
}

export async function appendTaskToRunningSession(
  promptText: string,
  targetSessionID?: string | null,
  options?: { directory?: string; subagent?: string }
): Promise<string> {
  const clean = promptText.trim();
  if (!clean) return "";
  const sid = targetSessionID ?? workspace.activeSessionID;
  if (sid && isSessionBusy(sid) && canAppendInTurn(sid)) {
    return dispatchSessionPrompt(clean, sid, {
      ...options,
      forceImmediate: true,
      steerMode: "append",
    });
  }
  return dispatchSessionPrompt(clean, sid, options);
}

type GoalAttachments = NonNullable<Parameters<typeof dispatchSessionPrompt>[2]>["attachments"];

/** Handles `/goal` from the composer. Called before any message is sent. */
export async function runGoalCommand(command: GoalCommand, sessionID: string | null, attachments?: GoalAttachments): Promise<void> {
  if (attachments?.length && command.kind !== "set") throw new Error(t("timeline.commandAttachmentsUnsupported"));
  if (command.kind === "invalid") {
    if (command.error === "invalid-max") {
      throw new Error(t("timeline.goalInvalidMax", { max: GOAL_MAX_CONTINUATIONS_LIMIT }));
    }
    throw new Error(t("timeline.goalObjectiveTooLong", { max: GOAL_MAX_OBJECTIVE_LENGTH }));
  }
  if (command.kind === "status") {
    if (!sessionID || !sessionGoal(sessionID)) throw new Error(t("timeline.goalCommandUsage"));
    return;
  }
  if (!sessionID) throw new Error(t("timeline.goalRequiresSession"));
  if (command.kind === "pause") return pauseSessionGoal(sessionID, "manual");
  if (command.kind === "clear") return clearSessionGoal(sessionID);
  if (command.kind === "resume") return resumeSessionGoal(sessionID);
  await startSessionGoal(sessionID, command.objective, command.maxContinuations, attachments);
}

// The goal must be visible to a fast idle event, but a rejected prompt must
// not leave a goal that a later, unrelated turn will continue without its files.
async function dispatchGoal(sessionID: string, goal: SessionGoal, prompt: string, attachments?: GoalAttachments) {
  if (isSessionDeleted(sessionID)) throw new Error(t("timeline.sessionUnavailable"));
  const previous = sessionGoal(sessionID);
  writeSessionGoal(sessionID, goal);
  const staged = sessionGoal(sessionID);
  try {
    await dispatchSessionPrompt(prompt, sessionID, { attachments });
  } catch (err) {
    if (!isSessionDeleted(sessionID) && sessionGoal(sessionID) === staged) {
      if (err instanceof Error && err.name === "RequestOutcomeUnknownError") pauseSessionGoal(sessionID, "error");
      else writeSessionGoal(sessionID, previous ? { ...previous } : null);
    }
    throw err;
  }
}

export async function startSessionGoal(
  sessionID: string,
  objective: string,
  maxContinuations?: number,
  attachments?: GoalAttachments
): Promise<void> {
  await dispatchGoal(sessionID, {
    objective,
    status: "active",
    continuations: 0,
    ...(maxContinuations !== undefined ? { maxContinuations } : {}),
    updatedAt: Date.now(),
  }, startPrompt(objective), attachments);
}

export async function resumeSessionGoal(sessionID: string): Promise<void> {
  const goal = sessionGoal(sessionID);
  if (!goal || goal.status === "active") return;
  await dispatchGoal(sessionID, {
    ...goal,
    status: "active",
    reason: undefined,
    continuations: 0,
    updatedAt: Date.now(),
  }, continuePrompt(goal.objective));
}

/**
 * Called when a session turns idle. Evaluates the finished turn and either sends
 * the next continuation, pauses, or records complete/blocked. It never runs while
 * queued prompts are waiting, and it reloads the transcript so it sees the new turn.
 */
export async function advanceSessionGoal(sessionID: string): Promise<void> {
  const goal = sessionGoal(sessionID);
  if (!goal || goal.status !== "active" || advancing.has(sessionID)) return;
  if ((workspace.queuedPromptsBySession[sessionID] ?? []).length > 0 || hasEditingQueuedPrompt(sessionID)) return;

  advancing.add(sessionID);
  try {
    await loadSessionMessagesOnly(sessionID);
    const current = sessionGoal(sessionID);
    if (!current || current.status !== "active" || isSessionBusy(sessionID)) return;

    const evidence = collectTurnEvidence(
      workspace.messagesBySession[sessionID] ?? [],
      Boolean(workspace.interruptedBySession[sessionID])
    );
    const decision = decideGoalTurn(
      evidence,
      current.continuations,
      resolveGoalMaxContinuations(current)
    );
    const now = Date.now();
    if (decision.kind === "continue") {
      writeSessionGoal(sessionID, { ...current, continuations: current.continuations + 1, updatedAt: now });
      await dispatchSessionPrompt(continuePrompt(current.objective), sessionID);
    } else if (decision.kind === "pause") {
      writeSessionGoal(sessionID, { ...current, status: "paused", reason: decision.reason, updatedAt: now });
    } else {
      writeSessionGoal(sessionID, {
        ...current,
        status: decision.kind === "complete" ? "complete" : "blocked",
        reason: decision.reason || undefined,
        updatedAt: now,
      });
    }
  } catch (err) {
    console.warn("advanceSessionGoal failed:", err);
  } finally {
    advancing.delete(sessionID);
  }
}

export type ComposerControlCommand =
  | { kind: "new" }
  | { kind: "diff" }
  | { kind: "undo" }
  | { kind: "btw"; question: string }
  | { kind: "mode"; mode: "plan" | "build"; prompt: string }
  | { kind: "fast"; action: "toggle" | "on" | "off"; prompt: string };

const MAX_CUSTOM_CMD_DIRS = 24;
const customCommandsByDir = new Map<string, Set<string>>();

export function recordWorkspaceCommandNames(dir: string | undefined, names: string[]): void {
  const key = dir || "__root__";
  if (customCommandsByDir.has(key)) customCommandsByDir.delete(key);
  while (customCommandsByDir.size >= MAX_CUSTOM_CMD_DIRS) {
    const oldest = customCommandsByDir.keys().next().value;
    if (oldest === undefined) break;
    customCommandsByDir.delete(oldest);
  }
  customCommandsByDir.set(key, new Set(names.map((n) => n.toLowerCase())));
}

function hasCustomWorkspaceCommand(dir: string | undefined, name: string): boolean {
  const set = customCommandsByDir.get(dir || "__root__");
  return Boolean(set?.has(name.toLowerCase()));
}

export function parseComposerControlCommand(
  text: string,
  directory?: string
): ComposerControlCommand | null {
  const trimmed = text.trim();
  const { reviews, rest } = splitInlineReviews(trimmed);
  const parsed = parseFolderReferencesFromPrompt(rest);
  const instruction = parsed.bodyText.trim();
  if (!instruction.startsWith("/")) return null;
  const cmdName = instruction.slice(1).split(/\s+/)[0]?.toLowerCase() || "";
  if (hasCustomWorkspaceCommand(directory, cmdName)) return null;

  // Only mode switches can carry these headers. Never treat e.g. /undo inside
  // an attachment-bearing prompt as a standalone local action.
  if (cmdName === "plan" || cmdName === "build") {
    const folders = parsed.hasFolders ? rest.split(/\r?\n\r?\n/, 1)[0] : "";
    const body = instruction.slice(cmdName.length + 1).trim();
    return { kind: "mode", mode: cmdName, prompt: [reviews, folders, body].filter(Boolean).join("\n\n") };
  }
  if (reviews || parsed.hasFolders) return null;

  if (/^\/(?:new|clear)$/i.test(trimmed)) return { kind: "new" };
  if (/^\/diff$/i.test(trimmed)) return { kind: "diff" };
  if (/^\/undo$/i.test(trimmed)) return { kind: "undo" };
  const btwMatch = trimmed.match(/^\/btw(?:\s+([\s\S]*))?$/i);
  if (btwMatch) {
    return { kind: "btw", question: (btwMatch[1] ?? "").trim() };
  }
  const fastMatch = trimmed.match(/^\/fast(?:\s+([\s\S]*))?$/i);
  if (fastMatch) {
    const rest = (fastMatch[1] ?? "").trim();
    if (!rest) return { kind: "fast", action: "toggle", prompt: "" };
    if (/^on$/i.test(rest)) return { kind: "fast", action: "on", prompt: "" };
    if (/^off$/i.test(rest)) return { kind: "fast", action: "off", prompt: "" };
    return { kind: "fast", action: "on", prompt: rest };
  }
  return null;
}

export function isPureLocalSlashCommand(text: string, directory?: string): boolean {
  const cmd = parseComposerControlCommand(text, directory);
  if (!cmd) return false;
  if (cmd.kind === "mode" || cmd.kind === "fast") return !cmd.prompt;
  return true;
}

// Resolve the user's mode before prepending reviews, pastes or references.
// A slash in any of those blocks is data, not a command.
export function prepareComposerSubmission(typed: string, directory: string, expand: (body: string) => string): PreparedComposerSubmission {
  const command = typed.trimStart().startsWith("/") ? parseComposerControlCommand(typed, directory) : null;
  return command?.kind === "mode"
    ? { prompt: expand(command.prompt), mode: command.mode }
    : { prompt: expand(typed), mode: null };
}

/**
 * Sends a prompt from the composer or any other caller: goal and local control
 * commands are handled locally, everything else is dispatched (or queued while busy).
 */
export async function submitSessionPrompt(
  input: string | PreparedComposerSubmission,
  targetSessionID?: string | null,
  options?: Parameters<typeof dispatchSessionPrompt>[2] & { onLocalCommandAccepted?: () => void }
): Promise<string> {
  const sid = targetSessionID ?? workspace.activeSessionID;
  const effectiveDir = options?.directory || sessionDirectory(sid) || workspace.rootDir || undefined;
  const controlCommand: ComposerControlCommand | null = typeof input === "string"
    ? parseComposerControlCommand(input, effectiveDir)
    : input.mode ? { kind: "mode", mode: input.mode, prompt: input.prompt } : null;
  if (controlCommand) {
    // Clear a local draft only after admission, but before /new or /undo
    // can switch the active draft. A bare /btw can always reopen a busy chat.
    if (controlCommand.kind === "btw") {
      if (!sid) throw new Error(t("timeline.sideChatNeedsSession"));
      if (controlCommand.question && isSideChatBusy(sid)) throw new Error(t("timeline.sideChatBusy"));
    }
    options?.onLocalCommandAccepted?.();
    switch (controlCommand.kind) {
      case "new":
        startNewThreadDraft();
        return "";
      case "diff":
        setWorkspace({ inspectorOpen: true, inspectorTab: "diffs" });
        return "";
      case "undo": {
        if (sid && canRevertSession(sid)) {
          const turns = workspace.messagesBySession[sid] ?? [];
          for (let i = turns.length - 1; i >= 0; i--) {
            if (turns[i].info.role === "user") {
              await revertToHere(sid, turns[i].info.id);
              break;
            }
          }
        }
        return "";
      }
      case "btw": {
        if (sid) {
          openSideChat();
          if (controlCommand.question) {
            const state = resolveSideChatModelState(sid);
            void submitSideChatQuestion(sid, controlCommand.question, {
              quote: "",
              providerID: state.model?.providerID,
              modelID: state.model?.modelID,
              runtime: state.runtime,
            });
          }
        }
        return "";
      }
      case "mode":
        setActiveAgent(controlCommand.mode, sid);
        if (!controlCommand.prompt) return "";
        return dispatchSessionPrompt(controlCommand.prompt, targetSessionID, { ...options, agent: controlCommand.mode });
      case "fast":
        if (controlCommand.action === "toggle") toggleFastMode(sid);
        else setFastMode(controlCommand.action === "on", sid);
        if (!controlCommand.prompt) return "";
        return dispatchSessionPrompt(controlCommand.prompt, targetSessionID, options);
    }
  }
  // Prepared content can begin with an example such as /goal or /subtask
  // from a collapsed paste. Never parse expanded data as another command.
  if (typeof input !== "string") return dispatchSessionPrompt(input.prompt, targetSessionID, options);
  const promptText = input;
  if (promptText.trim().toLowerCase() === "/compact") {
    const sid = targetSessionID ?? workspace.activeSessionID;
    const sel = workspace.selectedModel;
    if (sid && sel?.providerID && sel?.modelID && !isSessionBusy(sid)) {
      const compacted = await hoxiAPI.summarizeSession(
        sid,
        sel.providerID,
        sel.modelID,
        options?.directory || sessionDirectory(sid)
      );
      if (compacted) {
        await loadSessionMessagesOnly(sid);
      }
      return "";
    }
  }
  const goalCommand = parseGoalCommand(promptText);
  if (goalCommand) {
    await runGoalCommand(goalCommand, sid, options?.attachments);
    return "";
  }
  const subtasksCommand = parseSubtasksCommand(promptText);
  if (subtasksCommand) {
    if (subtasksCommand.kind === "usage") {
      throw new Error(t("timeline.subtasksCommandUsage"));
    }
    if (subtasksCommand.kind === "too-many-targets") {
      throw new Error(t("timeline.convoyTooManyTargetPaths", { max: subtasksCommand.max }));
    }
    if (subtasksCommand.kind === "spawn") {
      if (options?.attachments?.length) throw new Error(t("timeline.commandAttachmentsUnsupported"));
      await spawnBackgroundSubtask(
        subtasksCommand.prompt,
        targetSessionID ?? workspace.activeSessionID,
        options?.directory,
        options?.subagent,
        {
          ...(subtasksCommand.directory ? { directory: subtasksCommand.directory } : {}),
          ...(subtasksCommand.targetPaths?.length
            ? { targetPaths: subtasksCommand.targetPaths }
            : {}),
        }
      );
      return "";
    }
    return dispatchSessionPrompt(
      buildProposeSubtasksPrompt(subtasksCommand.goal),
      targetSessionID,
      options
    );
  }
  return dispatchSessionPrompt(promptText, targetSessionID, options);
}
