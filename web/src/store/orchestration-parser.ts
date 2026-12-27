// web/src/store/orchestration-parser.ts
// Pure parsers and prompt builders for subtask convoy markdown blocks and slash commands.
import type { ConvoyPlan, ConvoyTaskSpec } from "../services/orchestration-api";
import {
  MAX_CONVOY_TARGET_PATHS,
  normalizeConvoyTargetPaths,
  parseSubtaskSpawnArgs,
  validateConvoyTaskSpecs,
  type ConvoyTaskSpecsValidationError,
} from "./orchestration-scope";

export interface ParsedSubtaskPlan {
  title: string;
  concurrency: number;
  tasks: ConvoyTaskSpec[];
  autoStart?: boolean;
  validationError?: ConvoyTaskSpecsValidationError;
  invalidDependencyTaskIndices?: number[];
  duplicateRawIDByIndex?: Record<number, string>;
}

export type SubtasksCommand =
  | { kind: "propose"; goal: string }
  | { kind: "spawn"; prompt: string; directory?: string; targetPaths?: string[] }
  | { kind: "usage" }
  | { kind: "too-many-targets"; max: number };

const SUBTASK_PLAN_CODE_BLOCK_LANGS = ["hoxi-subtasks", "hoxi-convoy", "subtasks-plan"] as const;
const SUBTASK_PLAN_CODE_BLOCK_LANG_SET = new Set<string>(SUBTASK_PLAN_CODE_BLOCK_LANGS);

export function isSubtaskPlanCodeBlockLang(lang?: string): boolean {
  return SUBTASK_PLAN_CODE_BLOCK_LANG_SET.has((lang || "").trim().toLowerCase());
}

export function mayContainSubtaskPlanCodeBlock(text?: string | null): boolean {
  if (!text) return false;
  const lower = text.toLowerCase();
  return SUBTASK_PLAN_CODE_BLOCK_LANGS.some((lang) => lower.includes(lang));
}

function sanitizeSubtaskID(value: string): string {
  return value
    .trim()
    .toLowerCase()
    .replace(/[^a-z0-9_-]+/g, "-")
    .replace(/-{2,}/g, "-")
    .replace(/^-+|-+$/g, "");
}

export function parseSubtaskPlanBlock(raw: string): ParsedSubtaskPlan | null {
  const trimmed = (raw || "").trim();
  if (!trimmed) return null;
  let parsed: unknown;
  try {
    parsed = JSON.parse(trimmed);
  } catch {
    const start = trimmed.indexOf("{");
    const end = trimmed.lastIndexOf("}");
    if (start < 0 || end <= start) return null;
    try {
      parsed = JSON.parse(trimmed.slice(start, end + 1));
    } catch {
      return null;
    }
  }

  const obj = Array.isArray(parsed)
    ? { title: "", concurrency: 3, tasks: parsed }
    : (parsed as Record<string, unknown> | null);
  if (!obj || typeof obj !== "object" || !Array.isArray(obj.tasks)) return null;

  const rawTasks = obj.tasks as Array<Record<string, unknown>>;
  if (rawTasks.length === 0 || rawTasks.length > 20) return null;

  interface CandidateTask {
    rawID: string;
    sanitizedID: string;
    index: number;
    title: string;
    prompt: string;
    agent?: string;
    directory?: string;
    targetPaths?: string[];
    rawDeps: string[];
    invalidDeps: boolean;
  }

  const candidates: CandidateTask[] = [];
  const explicitIDs = new Set<string>();

  for (let i = 0; i < rawTasks.length; i++) {
    const item = rawTasks[i];
    if (!item || typeof item !== "object") continue;
    const prompt = typeof item.prompt === "string" ? item.prompt.trim() : "";
    if (!prompt) continue;
    const title = typeof item.title === "string" ? item.title.replace(/\s+/g, " ").trim() : "";
    const rawAgent = typeof item.agent === "string" ? item.agent.trim().replace(/^@+/, "") : "";
    const agent = rawAgent && /^[A-Za-z0-9._-]{1,64}$/.test(rawAgent) ? rawAgent : "";
    const directory = typeof item.directory === "string" ? item.directory.trim() : "";
    const targetPaths = Array.isArray(item.targetPaths)
      ? normalizeConvoyTargetPaths(
          item.targetPaths.filter((p): p is string => typeof p === "string")
        ).paths
      : [];
    const rawID = typeof item.id === "string" ? item.id.trim() : "";
    const sanitizedID = sanitizeSubtaskID(rawID);
    if (sanitizedID) explicitIDs.add(sanitizedID);

    const rawDeps: string[] = [];
    let invalidDeps = false;
    const preserveInvalidDep = (val: unknown) => {
      if (val === null) {
        rawDeps.push("null");
      } else if (typeof val === "number" || typeof val === "boolean") {
        rawDeps.push(String(val));
      } else if (val && typeof val === "object") {
        try {
          const serialized = JSON.stringify(val);
          if (serialized) rawDeps.push(serialized);
        } catch {
          /* ignore unserializable object */
        }
      }
    };
    const rawDependsField = item.dependsOn;
    if (rawDependsField !== undefined && rawDependsField !== null) {
      if (Array.isArray(rawDependsField)) {
        for (const dep of rawDependsField) {
          if (typeof dep === "string") {
            const cleanDep = dep.trim();
            if (!cleanDep) {
              invalidDeps = true;
            } else {
              rawDeps.push(cleanDep);
            }
          } else {
            invalidDeps = true;
            preserveInvalidDep(dep);
          }
        }
      } else {
        invalidDeps = true;
        if (typeof rawDependsField === "string") {
          const cleanDep = rawDependsField.trim();
          if (cleanDep) rawDeps.push(cleanDep);
        } else {
          preserveInvalidDep(rawDependsField);
        }
      }
    }

    candidates.push({
      rawID,
      sanitizedID,
      index: i,
      title,
      prompt,
      ...(agent ? { agent } : {}),
      ...(directory ? { directory } : {}),
      ...(targetPaths.length > 0 ? { targetPaths } : {}),
      rawDeps,
      invalidDeps,
    });
  }

  if (candidates.length === 0) return null;

  // Preserve duplicate explicit task IDs intact instead of silently renaming them
  // (which would otherwise rewrite dependents to point at the wrong task).
  const generatedFallbackIDs = new Set<string>();
  const idCounts = new Map<string, number>();
  const rawIDCounts = new Map<string, number>();
  const normalizedTasks = candidates.map((item) => {
    let id = item.sanitizedID;
    if (!id) {
      let n = item.index + 1;
      id = `task-${n}`;
      while (explicitIDs.has(id) || generatedFallbackIDs.has(id)) {
        n++;
        id = `task-${n}`;
      }
      generatedFallbackIDs.add(id);
    }
    idCounts.set(id, (idCounts.get(id) ?? 0) + 1);
    if (item.rawID) {
      rawIDCounts.set(item.rawID, (rawIDCounts.get(item.rawID) ?? 0) + 1);
    }
    return { ...item, id };
  });

  // Only map unambiguous raw IDs to their unique sanitized ID.
  const idMap = new Map<string, string>();
  let duplicateError: ConvoyTaskSpecsValidationError | null = null;
  let invalidDepsError: ConvoyTaskSpecsValidationError | null = null;
  const invalidDependencyTaskIndices: number[] = [];
  const duplicateRawIDByIndex: Record<number, string> = {};
  for (let i = 0; i < normalizedTasks.length; i++) {
    const t = normalizedTasks[i];
    if ((idCounts.get(t.id) ?? 0) > 1) {
      if (!duplicateError) duplicateError = { error: "duplicate-task-id", taskID: t.id };
    } else if (t.rawID && (rawIDCounts.get(t.rawID) ?? 0) > 1) {
      duplicateRawIDByIndex[i] = t.rawID;
      if (!duplicateError) duplicateError = { error: "duplicate-task-id", taskID: t.rawID };
    } else {
      idMap.set(t.id, t.id);
      if (t.rawID && rawIDCounts.get(t.rawID) === 1) {
        idMap.set(t.rawID, t.id);
      }
    }
    if (t.invalidDeps) {
      invalidDependencyTaskIndices.push(i);
      if (!invalidDepsError) {
        invalidDepsError = { error: "invalid-dependencies", taskID: t.id };
      }
    }
  }

  const tasks: ConvoyTaskSpec[] = normalizedTasks.map((t) => {
    const seen = new Set<string>();
    const dependsOn: string[] = [];
    for (const rawDep of t.rawDeps) {
      const trimmedDep = rawDep.trim();
      if (!trimmedDep) continue;
      const resolved = idMap.get(trimmedDep) ?? trimmedDep;
      if (seen.has(resolved)) continue;
      seen.add(resolved);
      dependsOn.push(resolved);
    }
    return {
      id: t.id,
      ...(t.title ? { title: t.title } : {}),
      prompt: t.prompt,
      ...(t.agent ? { agent: t.agent } : {}),
      ...(t.directory ? { directory: t.directory } : {}),
      ...(t.targetPaths?.length ? { targetPaths: t.targetPaths } : {}),
      ...(dependsOn.length > 0 ? { dependsOn } : {}),
    };
  });

  const validationError =
    duplicateError ?? invalidDepsError ?? validateConvoyTaskSpecs(tasks) ?? undefined;

  const rawConcurrency = typeof obj.concurrency === "number" ? Math.trunc(obj.concurrency) : 3;
  const concurrency = Math.max(1, Math.min(8, rawConcurrency || 3));
  const title = typeof obj.title === "string" ? obj.title.trim() : "";
  const autoStart = obj.autoStart === true;

  return {
    title,
    concurrency,
    tasks,
    ...(autoStart ? { autoStart: true } : {}),
    ...(validationError ? { validationError } : {}),
    ...(invalidDependencyTaskIndices.length > 0 ? { invalidDependencyTaskIndices } : {}),
    ...(Object.keys(duplicateRawIDByIndex).length > 0 ? { duplicateRawIDByIndex } : {}),
  };
}

export function parseSubtasksCommand(text: string): SubtasksCommand | null {
  const trimmed = (text || "").trim();
  const match = trimmed.match(/^\/(subtasks|convoy|subtask)(?:\s+([\s\S]*))?$/i);
  if (!match) return null;
  const cmd = match[1].toLowerCase();
  const rest = (match[2] ?? "").trim();
  if (cmd === "subtask") {
    if (!rest) return { kind: "usage" };
    const parsed = parseSubtaskSpawnArgs(rest);
    if (parsed.invalidOption || !parsed.prompt) return { kind: "usage" };
    if (parsed.tooManyTargets) return { kind: "too-many-targets", max: MAX_CONVOY_TARGET_PATHS };
    return {
      kind: "spawn",
      prompt: parsed.prompt,
      ...(parsed.directory ? { directory: parsed.directory } : {}),
      ...(parsed.targetPaths?.length ? { targetPaths: parsed.targetPaths } : {}),
    };
  }
  return { kind: "propose", goal: rest };
}

export function buildProposeSubtasksPrompt(goal?: string, planContext?: string): string {
  const cleanGoal = (goal || "").trim();
  const cleanContext = (planContext || "").trim();
  const header = cleanGoal
    ? `Please split the following objective into parallel coding subtasks:\n${cleanGoal}`
    : cleanContext
      ? `Please split our agreed plan below into parallel coding subtasks:\n\n${cleanContext}`
      : "Please split the current task and our agreed approach in this conversation into parallel coding subtasks.";

  return [
    header,
    "",
    "Output a brief overview followed by a fenced `hoxi-subtasks` JSON block with this exact schema so I can review and launch them in isolated Git worktrees:",
    "```hoxi-subtasks",
    '{"title":"Short plan title","concurrency":3,"tasks":[{"id":"task-1","title":"Short scannable task label (no paths or boilerplate)","prompt":"Self-contained instructions, file scope, constraints, and verification command","directory":"","targetPaths":[],"dependsOn":[]}]}',
    "```",
    "Rules:",
    "1. Use the fewest cohesive, self-contained subtasks needed (at most 6; keep it as 1 subtask if the work is small or tightly coupled rather than artificially splitting it). Each subtask runs in its own isolated Git worktree and cannot see the other subtasks' prompts.",
    "2. Put independent tasks in parallel (`dependsOn: []`); only add `dependsOn` when a task genuinely requires an earlier task's merged changes.",
    "3. When a task modifies a nested Git repository or specific files/directories, set optional `directory` and/or `targetPaths` (relative to the workspace root) to the paths it edits; if a task modifies an additional workspace folder, set `directory` to that folder's absolute path and keep `targetPaths` relative to that folder. Omit paths only read or mentioned in documentation.",
  ].join("\n");
}

const inspectWorktreeChanges = "Use `git -C <worktree> diff <base> --` with the worktree's base commit and `git -C <worktree> ls-files --others --exclude-standard` for untracked files. Compare with the current workspace HEAD before integrating.";

function convoyBaseRef(plan: ConvoyPlan, directory?: string): string {
  const base = plan.baseCommits?.[directory?.trim() || plan.directory];
  return base ? `, base \`${base}\`` : "";
}

export function buildConvoyCompletionSummaryPrompt(plan: ConvoyPlan): string {
  const hasMultiRoot = plan.tasks.some(
    (task) => task.workspaceDir && task.workspaceDir.trim() !== plan.directory.trim()
  );
  const lines: string[] = [
    `The parallel subtask convoy "${plan.title}" (${plan.id}) has finished with status: ${plan.status}.`,
    plan.mergedAt
      ? hasMultiRoot
        ? "All leaf subtask changes have been merged into this session's workspace and each corresponding additional workspace folder."
        : "All leaf subtask changes have been merged into this session's workspace."
      : "Here are the results from each subtask:",
    "",
  ];
  for (const task of plan.tasks) {
    const statusTag = task.status.toUpperCase();
    const detail = task.summary?.trim() || task.error?.trim() || "(no summary)";
    const base = !plan.mergedAt && plan.isolated ? convoyBaseRef(plan, task.workspaceDir) : "";
    lines.push(`- **${task.id}** [${statusTag}]${task.sessionID ? ` (session \`${task.sessionID}\`${base})` : ""}: ${detail}`);
  }
  if (!plan.mergedAt && plan.isolated) {
    if (plan.mergeError?.trim() && !plan.mergeError.trim().startsWith("merge conflict:")) {
      lines.push("", `Automatic merge failed: ${plan.mergeError.slice(0, 1200)}`,
        "Do not manually integrate changes or modify the workspace. Report the failure and ask the user to review the worktrees and access permissions.");
      return lines.join("\n");
    }
    lines.push(
      "",
      `IMPORTANT: If you integrate changes from unmerged subtask worktrees, perform a 3-way semantic merge. ${inspectWorktreeChanges} Never blindly copy whole files over this workspace because HEAD may have advanced.`
    );
  }
  lines.push(
    "",
    "Please review the completed subtask outcomes, verify the integrated state if needed, and summarize the final result."
  );
  return lines.join("\n");
}

export function buildConvoyConflictResolutionPrompt(
  plan: ConvoyPlan,
  errorDetail: string
): string {
  const lines: string[] = [
    `Automatic 3-way merge for the completed subtask convoy "${plan.title || plan.id}" (${plan.id}) failed with a conflict:`,
    "<convoy_merge_conflict>",
    (errorDetail || "merge conflict").trim().slice(0, 1200),
    "</convoy_merge_conflict>",
    "",
    "Subtask worktrees to integrate into this workspace:",
  ];
  for (const task of plan.tasks) {
    if (task.status !== "succeeded" || !task.sessionID) continue;
    const summary = task.summary?.trim() || task.prompt.trim().slice(0, 180);
    const taskWs = (task.workspaceDir || "").trim();
    const worktreePath =
      taskWs && taskWs !== (plan.directory || "").trim()
        ? `${taskWs.replace(/[\\/]+$/, "")}/.hoxi/worktrees/${task.sessionID}`
        : `.hoxi/worktrees/${task.sessionID}`;
    lines.push(
      `- **${task.id}** (session \`${task.sessionID}\`, branch \`hoxi/${task.sessionID}\`${convoyBaseRef(plan, taskWs)}, worktree \`${worktreePath}\`): ${summary}`
    );
  }
  lines.push(
    "",
    `IMPORTANT: ${inspectWorktreeChanges} Never blindly overwrite workspace files with raw copies (\`cp\` / \`shutil.copy\`), because newer commits may already exist in this workspace.`,
    "Please semantically combine all subtask diffs into the current workspace without losing any subtask's work or newer workspace commits, and run the relevant tests to verify."
  );
  return lines.join("\n");
}
