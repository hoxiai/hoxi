// web/src/store/orchestration-scope.ts
import { normalizeConvoyScope, type ConvoyTaskSpec } from "../services/orchestration-api";

export const MAX_CONVOY_TARGET_PATHS = 64;

export interface SubtaskSpawnScope {
  directory?: string;
  targetPaths?: string[];
  dependsOn?: string[];
}

export interface ParsedSubtaskSpawnArgs extends SubtaskSpawnScope {
  prompt: string;
  invalidOption?: boolean;
  tooManyTargets?: boolean;
}

export interface ParsedConvoyTargetPaths {
  paths: string[];
  exceededLimit: boolean;
  unclosedQuote: boolean;
}

export interface EditableTargetPathsState {
  targetPaths: string[];
  targetPathsInput?: string;
  targetPathsDirty?: boolean;
}

const TARGET_PATH_DELIM_RE = /[\n,;，；、]/;
const NEEDS_QUOTING_RE = /[\n,;，；、"]/;

// Follows Windows CommandLineToArgvW backslash rules inside double quotes:
// backslashes are literal unless immediately followed by a double quote, so
// Windows drive paths ("C:\My Project\editor") and UNC paths
// ("\\server\share\My Project") preserve their path separators intact.
function consumeDoubleQuotedBackslashes(
  input: string,
  start: number
): { text: string; next: number } {
  let j = start;
  while (j < input.length && input[j] === "\\") j++;
  const count = j - start;
  if (j < input.length && input[j] === '"') {
    const slashes = "\\".repeat(Math.floor(count / 2));
    if (count % 2 === 1) {
      return { text: slashes + '"', next: j + 1 };
    }
    return { text: slashes, next: j };
  }
  return { text: input.slice(start, j), next: j };
}

export function normalizeConvoyTargetPaths(
  paths?: readonly string[]
): { paths: string[]; exceededLimit: boolean } {
  if (!paths || paths.length === 0) {
    return { paths: [], exceededLimit: false };
  }
  const out: string[] = [];
  const seen = new Set<string>();
  for (const item of paths) {
    if (typeof item !== "string") continue;
    const clean = item.trim();
    if (!clean || seen.has(clean)) continue;
    seen.add(clean);
    out.push(clean);
  }
  return { paths: out, exceededLimit: out.length > MAX_CONVOY_TARGET_PATHS };
}

export function parseConvoyTargetPathsDetailed(raw: string): ParsedConvoyTargetPaths {
  if (!raw || !raw.trim()) {
    return { paths: [], exceededLimit: false, unclosedQuote: false };
  }
  const pieces: string[] = [];
  let current = "";
  let inQuote = false;
  let i = 0;
  while (i < raw.length) {
    const ch = raw[i];
    if (inQuote) {
      if (ch === "\\") {
        const consumed = consumeDoubleQuotedBackslashes(raw, i);
        current += consumed.text;
        i = consumed.next;
        continue;
      }
      if (ch === '"') {
        inQuote = false;
        i++;
        continue;
      }
      current += ch;
      i++;
      continue;
    }
    if (ch === '"') {
      inQuote = true;
      i++;
      continue;
    }
    if (TARGET_PATH_DELIM_RE.test(ch)) {
      pieces.push(current);
      current = "";
      i++;
      continue;
    }
    current += ch;
    i++;
  }
  pieces.push(current);
  const normalized = normalizeConvoyTargetPaths(pieces);
  return {
    paths: normalized.paths,
    exceededLimit: normalized.exceededLimit,
    unclosedQuote: inQuote,
  };
}

export function parseConvoyTargetPaths(raw: string): string[] {
  return parseConvoyTargetPathsDetailed(raw).paths;
}

function formatConvoyTargetPathToken(raw: string): string {
  const clean = raw.trim();
  if (!clean) return "";
  if (!NEEDS_QUOTING_RE.test(clean)) return clean;
  const escaped = clean
    .replace(/(\\+)(?=")/g, "$1$1")
    .replace(/"/g, '\\"')
    .replace(/(\\+)$/, "$1$1");
  return `"${escaped}"`;
}

export function formatConvoyTargetPaths(paths?: readonly string[]): string {
  if (!paths || paths.length === 0) return "";
  return paths.map(formatConvoyTargetPathToken).filter(Boolean).join(", ");
}

export function formatEditableTargetPathsInput(item: EditableTargetPathsState): string {
  if (item.targetPathsDirty) return item.targetPathsInput ?? "";
  return formatConvoyTargetPaths(item.targetPaths);
}

export function resolveEditableTargetPaths(item: EditableTargetPathsState): ParsedConvoyTargetPaths {
  if (item.targetPathsDirty) {
    return parseConvoyTargetPathsDetailed(item.targetPathsInput ?? "");
  }
  const normalized = normalizeConvoyTargetPaths(item.targetPaths);
  return {
    paths: normalized.paths,
    exceededLimit: normalized.exceededLimit,
    unclosedQuote: false,
  };
}

export function formatConvoyScopeSummary(
  directory?: string,
  targetPaths?: readonly string[] | string
): string {
  const dir = (directory ?? "").trim();
  const paths =
    typeof targetPaths === "string"
      ? parseConvoyTargetPaths(targetPaths)
      : (targetPaths ?? []).map((p) => p.trim()).filter(Boolean);
  if (dir && paths.length > 0) return `${dir} · ${paths.join(", ")}`;
  if (dir) return dir;
  return paths.join(", ");
}

function readNextShellToken(
  input: string,
  start: number
): { value: string; next: number; startsQuoted: boolean; unclosed: boolean } | null {
  let i = start;
  while (i < input.length && /\s/.test(input[i])) i++;
  if (i >= input.length) return null;
  let value = "";
  let quote = "";
  const startsQuoted = input[i] === '"' || input[i] === "'";
  while (i < input.length) {
    const ch = input[i];
    if (quote) {
      if (ch === "\\" && quote === '"') {
        const consumed = consumeDoubleQuotedBackslashes(input, i);
        value += consumed.text;
        i = consumed.next;
        continue;
      }
      if (ch === quote) {
        quote = "";
        i++;
        continue;
      }
      value += ch;
      i++;
      continue;
    }
    if (ch === '"' || ch === "'") {
      quote = ch;
      i++;
      continue;
    }
    if (/\s/.test(ch)) break;
    value += ch;
    i++;
  }
  return { value, next: i, startsQuoted, unclosed: quote !== "" };
}

function isAssignedValueQuoted(rawTokenSlice: string): boolean {
  const eqIdx = rawTokenSlice.indexOf("=");
  if (eqIdx < 0 || eqIdx + 1 >= rawTokenSlice.length) return false;
  const first = rawTokenSlice[eqIdx + 1];
  return first === '"' || first === "'";
}

export function parseSubtaskSpawnArgs(raw: string): ParsedSubtaskSpawnArgs {
  let pos = 0;
  let directory = "";
  const targetPaths: string[] = [];
  const seenTargets = new Set<string>();

  const pushTargets = (rawValue: string, quoted: boolean): boolean => {
    const parsed = quoted
      ? normalizeConvoyTargetPaths([rawValue]).paths
      : parseConvoyTargetPaths(rawValue);
    if (parsed.length === 0) return false;
    for (const p of parsed) {
      if (seenTargets.has(p)) continue;
      seenTargets.add(p);
      targetPaths.push(p);
    }
    return true;
  };

  while (pos < raw.length) {
    while (pos < raw.length && /\s/.test(raw[pos])) pos++;
    if (pos >= raw.length) break;
    const tokStart = pos;
    const tok = readNextShellToken(raw, pos);
    if (!tok) break;
    if (tok.startsQuoted) {
      pos = tokStart;
      break;
    }
    if (tok.value === "--") {
      pos = tok.next;
      break;
    }
    const lower = tok.value.toLowerCase();
    const eqIdx = lower.indexOf("=");
    if (eqIdx > 0) {
      const flag = lower.slice(0, eqIdx);
      const val = tok.value.slice(eqIdx + 1).trim();
      const valQuoted = isAssignedValueQuoted(raw.slice(tokStart, tok.next));
      if (flag === "--dir" || flag === "--directory") {
        if (tok.unclosed || !val) return { prompt: "", invalidOption: true };
        directory = val;
        pos = tok.next;
        continue;
      }
      if (flag === "--target" || flag === "--targets" || flag === "--path") {
        if (tok.unclosed || !pushTargets(val, valQuoted)) {
          return { prompt: "", invalidOption: true };
        }
        pos = tok.next;
        continue;
      }
      pos = tokStart;
      break;
    }
    if (lower === "--dir" || lower === "--directory") {
      const valTok = readNextShellToken(raw, tok.next);
      if (!valTok || valTok.unclosed || !valTok.value.trim()) {
        return { prompt: "", invalidOption: true };
      }
      directory = valTok.value.trim();
      pos = valTok.next;
      continue;
    }
    if (lower === "--target" || lower === "--targets" || lower === "--path") {
      const valTok = readNextShellToken(raw, tok.next);
      if (!valTok || valTok.unclosed || !pushTargets(valTok.value, valTok.startsQuoted)) {
        return { prompt: "", invalidOption: true };
      }
      pos = valTok.next;
      continue;
    }
    pos = tokStart;
    break;
  }

  return {
    prompt: raw.slice(pos).trim(),
    ...(directory ? { directory } : {}),
    ...(targetPaths.length > 0 ? { targetPaths } : {}),
    ...(targetPaths.length > MAX_CONVOY_TARGET_PATHS ? { tooManyTargets: true } : {}),
  };
}

export interface SubtaskPlanComparableTask {
  id: string;
  title?: string;
  agent?: string;
  workspaceDir?: string;
  directory?: string;
  targetPaths?: readonly string[];
  dependsOn?: readonly string[];
  prompt: string;
}

export interface SubtaskPlanComparable {
  title: string;
  directory?: string;
  concurrency?: number;
  parentSessionID?: string;
  tasks: readonly SubtaskPlanComparableTask[];
}

export interface EditableConvoyTaskInput extends EditableTargetPathsState {
  id: string;
  title: string;
  prompt: string;
  agent: string;
  depends: string;
  dependsInvalid?: boolean;
  duplicateRawID?: string;
  directory: string;
}

export type ConvoyTaskSpecsValidationError =
  | { error: "empty" | "invalid-task" | "unclosed-quote" | "too-many-targets" | "dependency-cycle" }
  | { error: "duplicate-task-id"; taskID: string }
  | { error: "invalid-dependencies"; taskID: string }
  | { error: "self-dependency"; taskID: string }
  | { error: "unknown-dependency"; taskID: string; depID: string };

export type BuildConvoyTaskSpecsResult =
  | { specs: ConvoyTaskSpec[] }
  | ConvoyTaskSpecsValidationError;

function hasTaskSpecDependencyCycle(tasks: readonly ConvoyTaskSpec[]): boolean {
  const indegree = new Map<string, number>();
  const edges = new Map<string, string[]>();
  for (const t of tasks) {
    const deps = t.dependsOn ?? [];
    indegree.set(t.id, deps.length);
    for (const dep of deps) {
      const list = edges.get(dep) ?? [];
      list.push(t.id);
      edges.set(dep, list);
    }
  }
  const queue: string[] = [];
  for (const [id, deg] of indegree.entries()) {
    if (deg === 0) queue.push(id);
  }
  let visited = 0;
  while (queue.length > 0) {
    const id = queue.shift()!;
    visited++;
    for (const next of edges.get(id) ?? []) {
      const nextDeg = (indegree.get(next) ?? 0) - 1;
      indegree.set(next, nextDeg);
      if (nextDeg === 0) queue.push(next);
    }
  }
  return visited !== tasks.length;
}

export function validateConvoyTaskSpecs(
  specs: readonly ConvoyTaskSpec[]
): ConvoyTaskSpecsValidationError | null {
  if (specs.length === 0) return { error: "empty" };
  const seen = new Set<string>();
  for (const spec of specs) {
    const id = spec.id.trim();
    const prompt = spec.prompt.trim();
    if (!id || !prompt) return { error: "invalid-task" };
    if (seen.has(id)) return { error: "duplicate-task-id", taskID: id };
    seen.add(id);
    if ((spec.targetPaths?.length ?? 0) > MAX_CONVOY_TARGET_PATHS) {
      return { error: "too-many-targets" };
    }
    for (const rawDep of spec.dependsOn ?? []) {
      const dep = rawDep.trim();
      if (!dep) continue;
      if (dep === id) return { error: "self-dependency", taskID: id };
    }
  }
  for (const spec of specs) {
    for (const rawDep of spec.dependsOn ?? []) {
      const dep = rawDep.trim();
      if (!dep) continue;
      if (!seen.has(dep)) {
        return { error: "unknown-dependency", taskID: spec.id, depID: dep };
      }
    }
  }
  if (hasTaskSpecDependencyCycle(specs)) return { error: "dependency-cycle" };
  return null;
}

export function buildConvoyTaskSpecs(
  items: readonly EditableConvoyTaskInput[],
  options?: { allowAgent?: boolean }
): BuildConvoyTaskSpecsResult {
  if (items.length === 0) return { error: "empty" };
  const allowAgent = options?.allowAgent !== false;
  const dupRawCounts = new Map<string, number>();
  for (const item of items) {
    if (item.duplicateRawID) {
      dupRawCounts.set(item.duplicateRawID, (dupRawCounts.get(item.duplicateRawID) ?? 0) + 1);
    }
  }
  const specs: ConvoyTaskSpec[] = [];
  for (const item of items) {
    const id = item.id.trim();
    if (item.duplicateRawID && (dupRawCounts.get(item.duplicateRawID) ?? 0) > 1) {
      return { error: "duplicate-task-id", taskID: item.duplicateRawID };
    }
    if (item.dependsInvalid) {
      return { error: "invalid-dependencies", taskID: id || item.id };
    }
    const prompt = item.prompt.trim();
    const taskTitle = item.title.replace(/\s+/g, " ").trim();
    const taskAgent = allowAgent ? item.agent.trim().replace(/^@+/, "") : "";
    const seenDeps = new Set<string>();
    const dependsOn: string[] = [];
    for (const rawDep of item.depends.split(",")) {
      const dep = rawDep.trim();
      if (!dep) continue;
      if (dep === id) return { error: "self-dependency", taskID: id };
      if (seenDeps.has(dep)) continue;
      seenDeps.add(dep);
      dependsOn.push(dep);
    }
    const taskDirectory = item.directory.trim();
    const resolvedTargets = resolveEditableTargetPaths(item);
    if (resolvedTargets.unclosedQuote) return { error: "unclosed-quote" };
    if (resolvedTargets.exceededLimit) return { error: "too-many-targets" };
    specs.push({
      id,
      ...(taskTitle ? { title: taskTitle } : {}),
      prompt,
      ...(taskAgent ? { agent: taskAgent } : {}),
      ...(taskDirectory ? { directory: taskDirectory } : {}),
      ...(resolvedTargets.paths.length > 0 ? { targetPaths: resolvedTargets.paths } : {}),
      ...(dependsOn.length > 0 ? { dependsOn } : {}),
    });
  }
  const validationError = validateConvoyTaskSpecs(specs);
  if (validationError) return validationError;
  return { specs };
}

function hashPlanSignature(input: string): string {
  let h1 = 0x811c9dc5;
  let h2 = 0x9e3779b1;
  for (let i = 0; i < input.length; i++) {
    const code = input.charCodeAt(i);
    h1 = Math.imul(h1 ^ code, 0x01000193);
    h2 = Math.imul(h2 ^ ((code + i) & 0xffff), 0x85ebca6b);
  }
  return `${(h1 >>> 0).toString(36)}_${(h2 >>> 0).toString(36)}`;
}

export function computeSubtaskPlanCardKey(
  plan: SubtaskPlanComparable,
  sessionID?: string | null,
  blockID?: string | null
): string {
  const sid = (sessionID || "").trim() || "root";
  const stableBlock = (blockID || "").trim();
  const taskPayload = plan.tasks
    .map((t) =>
      JSON.stringify([
        t.id,
        t.title || "",
        t.agent || "",
        t.directory || "",
        t.targetPaths ?? [],
        t.dependsOn ?? [],
        t.prompt,
      ])
    )
    .join("|");
  const digest = hashPlanSignature(`${plan.title}\0${plan.concurrency ?? 0}\0${taskPayload}`);
  const scope = stableBlock ? `${sid}::${stableBlock}` : sid;
  const shortSig = plan.tasks.map((t) => `${t.id}:${t.agent || ""}`).join("|");
  return `${scope}::${plan.title}::${shortSig}::${digest}`;
}

export function computeLegacySubtaskPlanCardKey(
  plan: SubtaskPlanComparable,
  sessionID?: string | null
): string {
  const sid = (sessionID || "").trim() || "root";
  const sig = plan.tasks.map((t) => `${t.id}:${t.agent || ""}:${t.prompt.slice(0, 48)}`).join("|");
  return `${sid}::${plan.title}::${sig}`;
}

function cleanPosixRelative(raw: string): string {
  const parts = raw.split("/");
  const stack: string[] = [];
  for (const part of parts) {
    if (!part || part === ".") continue;
    if (part === "..") {
      if (stack.length > 0 && stack[stack.length - 1] !== "..") {
        stack.pop();
      } else {
        stack.push("..");
      }
      continue;
    }
    stack.push(part);
  }
  return stack.length === 0 ? "." : stack.join("/");
}

interface ParsedAbsolutePath {
  root: string;
  caseInsensitive: boolean;
  segments: string[];
}

function parseAbsoluteScopePath(slashPath: string): ParsedAbsolutePath | null {
  let root = "";
  let rest = "";
  let caseInsensitive = false;
  const drive = slashPath.match(/^([A-Za-z]:)(?:\/(.*))?$/);
  if (drive) {
    root = drive[1].toLowerCase() + "/";
    rest = drive[2] ?? "";
    caseInsensitive = true;
  } else if (slashPath.startsWith("//")) {
    const unc = slashPath.match(/^\/\/([^/]+)\/([^/]+)(?:\/(.*))?$/);
    if (!unc) return null;
    root = `//${unc[1].toLowerCase()}/${unc[2].toLowerCase()}/`;
    rest = unc[3] ?? "";
    caseInsensitive = true;
  } else if (slashPath.startsWith("/")) {
    root = "/";
    rest = slashPath.slice(1);
  } else {
    return null;
  }
  const segments: string[] = [];
  for (const part of rest.split("/")) {
    if (!part || part === ".") continue;
    if (part === "..") {
      if (segments.length > 0) segments.pop();
      continue;
    }
    segments.push(part);
  }
  return { root, caseInsensitive, segments };
}

export function normalizeScopePathForCompare(value?: string, planDirectory?: string): string {
  const trimmed = (value || "").trim();
  if (!trimmed) return "";
  const slash = trimmed.replace(/\\/g, "/");
  const absVal = parseAbsoluteScopePath(slash);
  if (absVal) {
    const cleanDir = (planDirectory || "").trim().replace(/\\/g, "/");
    const absRoot = cleanDir ? parseAbsoluteScopePath(cleanDir) : null;
    if (absRoot && absVal.root === absRoot.root && absVal.segments.length >= absRoot.segments.length) {
      let within = true;
      for (let i = 0; i < absRoot.segments.length; i++) {
        const a = absVal.segments[i];
        const b = absRoot.segments[i];
        if (absVal.caseInsensitive ? a.toLowerCase() !== b.toLowerCase() : a !== b) {
          within = false;
          break;
        }
      }
      if (within) {
        const rel = absVal.segments.slice(absRoot.segments.length);
        return rel.length === 0 ? "." : rel.join("/");
      }
    }
    return absVal.root + absVal.segments.join("/");
  }
  return cleanPosixRelative(slash);
}

function normalizeScopeListForCompare(paths?: readonly string[], planDirectory?: string): string[] {
  const out: string[] = [];
  const seen = new Set<string>();
  for (const item of normalizeConvoyTargetPaths(paths).paths) {
    const norm = normalizeScopePathForCompare(item, planDirectory);
    if (!norm || seen.has(norm)) continue;
    seen.add(norm);
    out.push(norm);
  }
  return out;
}

function sameStringArray(a: readonly string[], b: readonly string[]): boolean {
  return a.length === b.length && a.every((item, idx) => item === b[idx]);
}

function taskCompareRoot(
  task: Pick<ConvoyTaskSpec, "directory" | "workspaceDir">,
  planDirectory?: string,
  sharedWorkspaceDir?: string
): string | undefined {
  const wsDir = (task.workspaceDir || "").trim();
  if (wsDir) return wsDir;
  const shared = (sharedWorkspaceDir || "").trim();
  const normDir = normalizeScopePathForCompare(task.directory, planDirectory);
  if (shared && normDir && parseAbsoluteScopePath(normDir)) {
    const relToShared = normalizeScopePathForCompare(normDir, shared);
    if (relToShared && !parseAbsoluteScopePath(relToShared)) {
      return shared;
    }
  }
  if (normDir && parseAbsoluteScopePath(normDir)) {
    return normDir;
  }
  return planDirectory;
}

export function doesConvoyPlanMatchSubtaskPlan(
  plan: SubtaskPlanComparable,
  parsed: SubtaskPlanComparable,
  sessionID?: string | null,
  planDirectory?: string
): boolean {
  const sid = (sessionID || "").trim();
  const planParent = (plan.parentSessionID || "").trim();
  if (sid && planParent && planParent !== sid) return false;
  if (plan.tasks.length !== parsed.tasks.length) return false;
  const rootDir = planDirectory || plan.directory || parsed.directory;
  for (let i = 0; i < parsed.tasks.length; i++) {
    const a = plan.tasks[i];
    const b = parsed.tasks[i];
    if (a.id !== b.id) return false;
    if ((a.agent || "").trim() !== (b.agent || "").trim()) return false;
    if (a.prompt.trim() !== b.prompt.trim()) return false;
    if (
      normalizeScopePathForCompare(a.directory, rootDir) !==
      normalizeScopePathForCompare(b.directory, rootDir)
    ) {
      return false;
    }
    const sharedWs = (a.workspaceDir || b.workspaceDir || "").trim();
    const targetRootA = taskCompareRoot(a, rootDir, sharedWs);
    const targetRootB = taskCompareRoot(b, rootDir, sharedWs);
    if (
      !sameStringArray(
        normalizeScopeListForCompare(a.targetPaths, targetRootA),
        normalizeScopeListForCompare(b.targetPaths, targetRootB)
      )
    ) {
      return false;
    }
    if (!sameStringArray(a.dependsOn ?? [], b.dependsOn ?? [])) return false;
  }
  return true;
}

export function hasContradictingExplicitSubtaskScope(
  plan: SubtaskPlanComparable,
  parsed: SubtaskPlanComparable,
  planDirectory?: string
): boolean {
  if (plan.tasks.length !== parsed.tasks.length) return false;
  const rootDir = planDirectory || plan.directory || parsed.directory;
  for (let i = 0; i < parsed.tasks.length; i++) {
    const a = plan.tasks[i];
    const b = parsed.tasks[i];
    if (a.id !== b.id) return false;
    const dirA = normalizeScopePathForCompare(a.directory, rootDir);
    const dirB = normalizeScopePathForCompare(b.directory, rootDir);
    if (dirA && dirB && dirA !== dirB) return true;
    const sharedWs = (a.workspaceDir || b.workspaceDir || "").trim();
    const targetsA = normalizeScopeListForCompare(a.targetPaths, taskCompareRoot(a, rootDir, sharedWs));
    const targetsB = normalizeScopeListForCompare(b.targetPaths, taskCompareRoot(b, rootDir, sharedWs));
    if (targetsA.length > 0 && targetsB.length > 0 && !sameStringArray(targetsA, targetsB)) {
      return true;
    }
  }
  return false;
}

export async function normalizeComparablePlansForRecovery<T extends SubtaskPlanComparable>(
  planDirectory: string,
  plans: readonly T[],
  parentSessionID?: string | null
): Promise<{ directory: string; plans: T[] }> {
  const dir = (planDirectory || "").trim();
  const parentSid = (parentSessionID || "").trim();
  if (!dir || plans.length === 0) return { directory: dir, plans: [...plans] };
  const flattened: Array<{ directory?: string; targetPaths?: string[] }> = [];
  let hasExplicitScope = false;
  for (const plan of plans) {
    for (const task of plan.tasks) {
      const taskDir = (task.directory || "").trim();
      const targetPaths = task.targetPaths?.length ? [...task.targetPaths] : undefined;
      if (taskDir || targetPaths?.length) hasExplicitScope = true;
      flattened.push({
        ...(taskDir ? { directory: taskDir } : {}),
        ...(targetPaths ? { targetPaths } : {}),
      });
    }
  }
  if (!hasExplicitScope || flattened.length === 0) {
    return { directory: dir, plans: [...plans] };
  }
  const normalizedTasks: Array<{
    workspaceDir?: string;
    directory?: string;
    targetPaths?: string[];
    valid: boolean;
  }> = [];
  let effectiveDir = dir;
  for (let offset = 0; offset < flattened.length; offset += 200) {
    const batch = flattened.slice(offset, offset + 200);
    const res = await normalizeConvoyScope({
      directory: dir,
      ...(parentSid ? { parentSessionID: parentSid } : {}),
      tasks: batch,
    });
    if (!res || !Array.isArray(res.tasks) || res.tasks.length !== batch.length) {
      throw new Error("Invalid scope normalization response");
    }
    if (res.directory) effectiveDir = res.directory;
    normalizedTasks.push(...res.tasks);
  }
  let cursor = 0;
  const normalizedPlans = plans.map((plan) => {
    const nextTasks = plan.tasks.map((task) => {
      const norm = normalizedTasks[cursor++];
      if (!norm || !norm.valid) return task;
      return {
        ...task,
        ...(norm.workspaceDir ? { workspaceDir: norm.workspaceDir } : {}),
        directory: norm.directory || undefined,
        targetPaths: norm.targetPaths?.length ? norm.targetPaths : undefined,
      };
    });
    return { ...plan, directory: effectiveDir || plan.directory, tasks: nextTasks };
  });
  return { directory: effectiveDir, plans: normalizedPlans };
}

