// web/src/components/timeline/tool-card-state.ts
import { untrack } from "solid-js";
import { unwrap } from "solid-js/store";
import type { MessagePart, SnapshotFileDiff } from "../../services/sse-types";
import {
  ensureChildSubagentSessionLoaded,
  extractChildSubagentSessionId,
  extractTodoItemsFromPart,
  findTaskCycleStart,
  type MessageTurn,
  normalizeFolderPath,
  resolveRootSessionID,
  resultFilePath,
  sessionDirectory,
  stripRootPrefix,
  workspace,
  workspaceFoldersForDir,
} from "../../store/workspace";
import { prefersFilePreview } from "../inspector/file-navigation";
import {
  countDiffLines,
  extractTargetFile,
  isEditingTool,
  isTaskTool,
  parseUnifiedHunkBounds,
  resolveToolInput,
  stripLegacyPatchStatus,
  type DiagnosticItem,
  type ToolPart,
} from "./tool-card-helpers";
import {
  accumulateCycleFileDiff,
  finalizeCycleFileDiff,
  isRealFileDiff,
  normalizeToolDiffText,
  type TrackedFileDiff,
} from "./diff-line-counts";

export { isRealFileDiff };

export function normalizeWorkspaceRelPath(raw: string, sessionID?: string): string {
  let trimmed = (raw || "").trim();
  if (!trimmed) return "";
  if (prefersFilePreview() && /^(?:[\\/]|[a-z]:|file:\/\/)/i.test(trimmed)) {
    return resultFilePath(trimmed, sessionDirectory(sessionID || workspace.activeSessionID) || "");
  }
  const rel = stripRootPrefix(trimmed, workspace.rootDir);
  if (rel !== null) {
    trimmed = rel === "." ? "" : rel;
  } else {
    trimmed = trimmed.replace(/\\/g, "/").replace(/^\.\/+/, "");
  }
  return trimmed.replace(/^\.hoxi\/worktrees\/[^/]+\/+/, "");
}

// /tmp, macOS per-user /var/folders/<a>/<b>/T, and Windows user / system Temp.
const SYSTEM_TEMP_PATH =
  /^(?:\/(?:private\/)?tmp(?:\/|$)|\/(?:private\/)?var\/folders\/[^/]+\/[^/]+\/T(?:\/|$)|[a-z]:[\\/](?:users[\\/][^\\/]+[\\/]appdata[\\/]local[\\/]temp|windows[\\/]temp)(?:[\\/]|$))/i;

// Compares through normalizeFolderPath so `C:\Temp\p` and `c:/Temp/p` agree on
// separators; Windows drive paths are case-insensitive.
function isUnderDir(file: string, dir: string): boolean {
  let f = normalizeFolderPath(file);
  let base = normalizeFolderPath(dir);
  if (!f || !base) return false;
  if (/^[A-Za-z]:/.test(f) && /^[A-Za-z]:/.test(base)) {
    f = f.toLowerCase();
    base = base.toLowerCase();
  }
  base = base.replace(/\/+$/, "");
  return Boolean(base) && (f === base || f.startsWith(`${base}/`));
}

/**
 * Scratch files the agent wrote into a system temp directory are not project
 * changes. A project folder or session directory that itself lives in temp
 * still counts.
 */
export function isSessionScratchFile(file: string, sessionID: string): boolean {
  if (!SYSTEM_TEMP_PATH.test(file)) return false;
  const dir = sessionDirectory(sessionID) || workspace.rootDir;
  const roots = [dir, workspace.rootDir, ...(dir ? workspaceFoldersForDir(dir).map((f) => f.path) : [])];
  return !roots.some((root) => root && isUnderDir(file, root));
}


export function enrichDiffWithWorktree(
  d: SnapshotFileDiff,
  wtDiffs: SnapshotFileDiff[] | undefined,
  isolated?: boolean
): SnapshotFileDiff {
  if (!wtDiffs || wtDiffs.length === 0) return d;
  const norm = normalizeWorkspaceRelPath(d.file);
  if (!norm) return d;
  const wt =
    wtDiffs.find((w) => w.file === norm) ??
    wtDiffs.find((w) => {
      const wn = normalizeWorkspaceRelPath(w.file);
      return wn === norm || wn.endsWith(`/${norm}`) || norm.endsWith(`/${wn}`);
    });
  if (!wt) return d;
  const sameCounts =
    (d.additions ?? 0) === (wt.additions ?? 0) &&
    (d.deletions ?? 0) === (wt.deletions ?? 0);
  const canUseWtPatch =
    Boolean(wt.patch) &&
    !d.patch &&
    (Boolean(isolated) || sameCounts || (d.before === undefined && d.after === undefined));
  const nextPatch = d.patch || (canUseWtPatch ? wt.patch : undefined);
  const nextStamp = d.stamp || (canUseWtPatch || sameCounts ? wt.stamp : undefined);
  const nextStatus = d.status || wt.status;
  const nextRepo = d.repo || wt.repo;
  const nextRepoDir = d.repoDir || wt.repoDir;
  const nextBranch = d.branch || wt.branch;
  const nextGenerated = d.generatedLike ?? wt.generatedLike;
  const nextLarge = d.large ?? (sameCounts ? wt.large : undefined);
  if (
    nextPatch === d.patch &&
    nextStamp === d.stamp &&
    nextStatus === d.status &&
    nextRepo === d.repo &&
    nextRepoDir === d.repoDir &&
    nextBranch === d.branch &&
    nextGenerated === d.generatedLike &&
    nextLarge === d.large
  ) {
    return d;
  }
  return {
    ...d,
    patch: nextPatch,
    stamp: nextStamp,
    status: nextStatus,
    repo: nextRepo,
    repoDir: nextRepoDir,
    branch: nextBranch,
    generatedLike: nextGenerated,
    large: nextLarge,
  };
}

function resolveDiffOwnerSessionID(sessionID: string): string {
  if (!sessionID) return sessionID;
  const cur = resolveRootSessionID(sessionID) || sessionID;
  if (
    cur === sessionID &&
    !workspace.diffsBySession[cur] &&
    !workspace.worktreeDiffsBySession[cur] &&
    workspace.activeSessionID &&
    workspace.activeSessionID !== cur
  ) {
    return workspace.activeSessionID;
  }
  return cur;
}

function matchSessionDiff(
  sessionID: string,
  file: string
): SnapshotFileDiff | undefined {
  const norm = normalizeWorkspaceRelPath(file);
  if (!norm) return undefined;
  const ownerID = resolveDiffOwnerSessionID(sessionID);
  const wtDiffs = workspace.worktreeDiffsBySession[ownerID] ?? [];
  const isolated = workspace.worktreeBySession[ownerID]?.isolated;
  const diffs = workspace.diffsBySession[ownerID] ?? [];
  const exact = diffs.find((d) => d.file === norm);
  if (exact) return enrichDiffWithWorktree(exact, wtDiffs, isolated);
  const suffix = diffs.find(
    (d) => d.file.endsWith(`/${norm}`) || norm.endsWith(`/${d.file}`)
  );
  if (suffix) return enrichDiffWithWorktree(suffix, wtDiffs, isolated);
  return (
    wtDiffs.find((d) => d.file === norm) ??
    wtDiffs.find((d) => d.file.endsWith(`/${norm}`) || norm.endsWith(`/${d.file}`))
  );
}

function enrichToolDiffMeta(
  entry: SnapshotFileDiff,
  sessionID?: string
): SnapshotFileDiff {
  if (!sessionID) return entry;
  const existing = matchSessionDiff(sessionID, entry.file);
  if (!existing) return entry;
  const sameCounts =
    (entry.additions ?? 0) === (existing.additions ?? 0) &&
    (entry.deletions ?? 0) === (existing.deletions ?? 0);
  const canUseExistingPatch =
    Boolean(existing.patch) &&
    !entry.patch &&
    sameCounts &&
    entry.before === undefined &&
    entry.after === undefined;
  return {
    ...entry,
    patch: entry.patch || (canUseExistingPatch ? existing.patch : undefined),
    stamp: entry.stamp || (sameCounts ? existing.stamp : undefined),
    status: entry.status || existing.status,
    repo: entry.repo || existing.repo,
    branch: entry.branch || existing.branch,
    generatedLike: entry.generatedLike ?? existing.generatedLike,
  };
}

/**
 * Parses OpenCode `apply_patch` input (`*** Update/Add/Delete File: <path>`)
 * into per-file SnapshotFileDiff entries so filenames, +/- line counts, and inline diffs
 * work both while streaming and after completion.
 */
export function parseApplyPatchText(
  patchText: string,
  sessionID?: string
): SnapshotFileDiff[] {
  if (!patchText || typeof patchText !== "string") return [];
  const lines = patchText.replace(/\r\n/g, "\n").split("\n");
  const results: SnapshotFileDiff[] = [];

  let currentFile = "";
  let movedFrom = "";
  let currentOp: "add" | "update" | "delete" = "update";
  let hunkLines: string[] = [];

  const flushCurrent = () => {
    if (!currentFile) return;
    const normFile = normalizeWorkspaceRelPath(currentFile, sessionID);
    const normMovedFrom = movedFrom ? normalizeWorkspaceRelPath(movedFrom, sessionID) : undefined;
    movedFrom = "";
    if (!normFile) return;

    let additions = 0;
    let deletions = 0;
    const hunks: string[][] = [];
    let currentHunk: string[] = [];

    for (const hl of hunkLines) {
      if (hl.startsWith("*** ") || hl.startsWith("\\")) continue;
      if (hl.startsWith("@@")) {
        if (currentHunk.length > 0) hunks.push(currentHunk);
        currentHunk = [];
        continue;
      }
      if (hl.startsWith("+")) {
        additions++;
        currentHunk.push(hl);
      } else if (hl.startsWith("-")) {
        deletions++;
        currentHunk.push(hl);
      } else if (hl.startsWith(" ") || hl === "") {
        currentHunk.push(hl.startsWith(" ") ? hl : ` ${hl}`);
      } else {
        currentHunk.push(` ${hl}`);
      }
    }
    if (currentHunk.length > 0) hunks.push(currentHunk);

    let oldStart = 1;
    let newStart = 1;
    const formattedHunks = hunks.map((lines) => {
      let oldCount = 0;
      let newCount = 0;
      for (const l of lines) {
        if (l.startsWith("-")) oldCount++;
        else if (l.startsWith("+")) newCount++;
        else {
          oldCount++;
          newCount++;
        }
      }
      const hdr = `@@ -${oldStart},${oldCount} +${newStart},${newCount} @@`;
      oldStart += Math.max(1, oldCount) + 3;
      newStart += Math.max(1, newCount) + 3;
      return `${hdr}\n${lines.join("\n")}`;
    });

    const header = `--- a/${normFile}\n+++ b/${normFile}\n`;
    const entry: SnapshotFileDiff = {
      file: normFile,
      patch: formattedHunks.length > 0 ? `${header}${formattedHunks.join("\n")}\n` : undefined,
      additions,
      deletions,
      movedFrom: normMovedFrom && normMovedFrom !== normFile ? normMovedFrom : undefined,
      status: currentOp === "add" ? "added" : currentOp === "delete" ? "deleted" : "modified",
    };
    if (formattedHunks.length === 0 && additions === 0 && deletions === 0 && sessionID) {
      const existing = matchSessionDiff(sessionID, normFile);
      if (existing && (existing.patch || existing.before !== undefined || existing.after !== undefined)) {
        results.push(existing);
        return;
      }
    }
    results.push(enrichToolDiffMeta(entry, sessionID));
  };

  const cleanUnified = (raw: string) => {
    const trimmed = raw.split("\t")[0].trim();
    const unquoted = trimmed.length >= 2 && trimmed.startsWith('"') && trimmed.endsWith('"')
      ? trimmed.slice(1, -1).replace(/\\(["\\])/g, "$1")
      : trimmed;
    return unquoted.replace(/^[ab]\//, "");
  };
  let inHunk = false, hasBounds = false, oldRem = 0, newRem = 0;

  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    const m = line.match(/^\*\*\*\s+(Update|Add|Delete)\s+File:\s*(.+)$/);
    if (m) {
      flushCurrent();
      const op = m[1].toLowerCase();
      currentOp = op === "add" ? "add" : op === "delete" ? "delete" : "update";
      currentFile = m[2].trim();
      hunkLines = [];
      inHunk = currentOp !== "update"; hasBounds = false;
      continue;
    }
    const moveMatch = line.match(/^\*\*\*\s+Move to:\s*(.+)$/);
    if (moveMatch && currentFile) {
      if (!movedFrom) movedFrom = currentFile;
      currentFile = moveMatch[1].trim();
      continue;
    }
    if (line.startsWith("--- ") && i + 1 < lines.length && lines[i + 1].startsWith("+++ ")) {
      if (!inHunk || (hasBounds ? oldRem <= 0 && newRem <= 0 : Boolean(lines[i + 2]?.startsWith("@@")))) {
        flushCurrent();
        const oldP = lines[i].slice(4).split("\t")[0].trim();
        const newP = lines[i + 1].slice(4).split("\t")[0].trim();
        currentOp = oldP === "/dev/null" ? "add" : newP === "/dev/null" ? "delete" : "update";
        currentFile = cleanUnified(newP === "/dev/null" ? oldP : newP);
        hunkLines = []; inHunk = false; hasBounds = false;
        i++;
        continue;
      }
    }
    if (line.startsWith("diff --git ") || line.startsWith("*** End Patch")) {
      flushCurrent();
      currentFile = ""; hunkLines = []; inHunk = false; hasBounds = false;
      continue;
    }
    if (line.startsWith("@@")) {
      const bounds = parseUnifiedHunkBounds(line);
      inHunk = true; hasBounds = Boolean(bounds);
      oldRem = bounds ? bounds[0] : 0; newRem = bounds ? bounds[1] : 0;
    } else if (inHunk) {
      if (line.startsWith("+")) newRem--;
      else if (line.startsWith("-")) oldRem--;
      else if (line.startsWith(" ") || line === "") { oldRem--; newRem--; }
    }
    if (currentFile) hunkLines.push(line);
  }
  flushCurrent();
  return results;
}

export function extractTargetFiles(part: ToolPart): string[] {
  const single = extractTargetFile(part);
  const state = part.state;
  const input = resolveToolInput(part);
  const meta = state.status !== "pending" ? state.metadata : undefined;
  const out: string[] = [];
  const add = (p?: string | null) => {
    const norm = normalizeWorkspaceRelPath(p || "");
    if (norm && !out.includes(norm)) out.push(norm);
  };

  if (single) add(single);
  if (Array.isArray(meta?.files)) {
    for (const f of meta.files) {
      if (typeof f === "string") add(stripLegacyPatchStatus(f));
      else if (f && typeof f === "object") {
        const rel = typeof f.relativePath === "string" ? f.relativePath : "";
        const abs = typeof f.filePath === "string" ? f.filePath : "";
        add((rel && !rel.startsWith("..") ? rel : abs) || rel || f.movePath || f.file || f.path);
      }
    }
  }
  const patchText = [input.patchText, input.patch, input.diff].find(
    (v): v is string => typeof v === "string" && v.length > 0
  );
  if (patchText) {
    for (const d of parseApplyPatchText(patchText)) {
      add(d.file);
    }
  }
  return out;
}

export function resolveLoadedContextFiles(part: ToolPart): string[] {
  const state = part.state;
  if (state.status !== "completed") return [];
  const loaded = state.metadata?.loaded;
  if (!Array.isArray(loaded)) return [];
  return loaded
    .filter((entry): entry is string => typeof entry === "string")
    .map((entry) => normalizeWorkspaceRelPath(entry));
}

function toPositiveInt(val: unknown): number | undefined {
  if (typeof val === "number" && Number.isFinite(val)) {
    const n = Math.trunc(val);
    return n > 0 ? n : undefined;
  }
  if (typeof val === "string" && /^\d+$/.test(val.trim())) {
    const n = Number.parseInt(val.trim(), 10);
    return n > 0 ? n : undefined;
  }
  return undefined;
}

export function resolveReadLineRange(part: ToolPart): string | undefined {
  const input = resolveToolInput(part);
  const start = toPositiveInt(input.StartLine ?? input.start_line ?? input.startLine);
  const end = toPositiveInt(input.EndLine ?? input.end_line ?? input.endLine);
  if (start !== undefined && end !== undefined) {
    return end > start ? `${start}-${end}` : `${start}`;
  }
  if (start !== undefined) return `${start}+`;
  if (end !== undefined) return `1-${end}`;

  const offset = toPositiveInt(input.offset);
  const limit = toPositiveInt(input.limit);
  if (offset !== undefined && limit !== undefined) {
    const endLine = offset + limit - 1;
    return endLine > offset ? `${offset}-${endLine}` : `${offset}`;
  }
  if (limit !== undefined) {
    return limit > 1 ? `1-${limit}` : "1";
  }
  if (offset !== undefined && offset > 1) {
    return `${offset}+`;
  }
  return undefined;
}

export function resolveTaskSubagentType(part: ToolPart): string {
  const input = resolveToolInput(part);
  const meta = part.state.metadata as Record<string, unknown> | undefined;
  const raw =
    (typeof meta?.subagentType === "string" && meta.subagentType.trim()) ||
    (typeof meta?.subagent_type === "string" && meta.subagent_type.trim()) ||
    (typeof input.subagent_type === "string" && input.subagent_type.trim()) ||
    "";
  return raw.replace(/^@+/, "");
}

/** Tool input is an LLM hint. Only show the execution metadata. */
export function resolveTaskModel(part: ToolPart): string {
  const meta = part.state.metadata;
  if (typeof meta?.providerID === "string" && typeof meta.modelID === "string" && meta.providerID && meta.modelID) {
    return `${meta.providerID}/${meta.modelID}`;
  }
  return typeof meta?.model === "string" ? meta.model.trim() : "";
}

export function resolveToolArgPills(part: ToolPart): string[] {
  const input = resolveToolInput(part);
  const pills: string[] = [];
  if (typeof input.pattern === "string" && input.pattern && extractTargetFile(part)) {
    pills.push(`pattern=${input.pattern}`);
  }
  if (typeof input.include === "string" && input.include) pills.push(`include=${input.include}`);
  if (typeof input.DurationSeconds === "number") pills.push(`${input.DurationSeconds}s`);
  if (part.state.status === "completed") {
    const matches = part.state.metadata?.matches ?? part.state.metadata?.count;
    if (typeof matches === "number") {
      pills.push(`${matches} ${matches === 1 ? "match" : "matches"}`);
    }
  }
  return pills;
}

export function resolveToolTodoItems(part: ToolPart): Array<{ content: string; status: string }> {
  return extractTodoItemsFromPart(part);
}

function maybeUntrack<T>(track: boolean, fn: () => T): T {
  return track ? fn() : untrack(fn);
}

function resolveToolFileDiffsTracked(
  part: ToolPart,
  isEdit: boolean,
  primaryFile: string,
  fallbackSessionID?: string,
  trackSessionDiffs = true,
  hydration?: { needsDiff: boolean }
): TrackedFileDiff[] {
  if (!isEdit || part.state.status === "error") return [];
  const state = part.state;
  const rawState = unwrap(state) as object;
  const meta = state.status !== "pending" ? state.metadata : undefined;
  const diffSessionID = fallbackSessionID || part.sessionID;
  const enrich = (entry: SnapshotFileDiff) => {
    const out = maybeUntrack(trackSessionDiffs, () => enrichToolDiffMeta(entry, diffSessionID));
    if (hydration && !out.patch && out.before === undefined && out.after === undefined) hydration.needsDiff = true;
    return out;
  };
  const matchDiff = (file: string) => {
    const out = maybeUntrack(trackSessionDiffs, () => matchSessionDiff(diffSessionID, file));
    if (hydration && (!out || !isRealFileDiff(out))) hydration.needsDiff = true;
    return out;
  };

  // 1. Multi-file metadata from OpenCode / native `apply_patch` (`metadata.files`)
  if (Array.isArray(meta?.files) && meta.files.length > 0) {
    const list: TrackedFileDiff[] = [];
    for (const item of meta.files) {
      if (!item || typeof item !== "object") continue;
      const rel = typeof item.relativePath === "string" ? item.relativePath : "";
      const abs = typeof item.filePath === "string" ? item.filePath : "";
      const rawPath = (rel && !rel.startsWith("..") ? rel : abs) || rel || item.file || item.path;
      const file = normalizeWorkspaceRelPath(String(rawPath || ""), diffSessionID);
      if (!file) continue;
      const patch = typeof item.diff === "string" ? item.diff : undefined;
      const before = typeof item.before === "string" ? item.before : undefined;
      const after = typeof item.after === "string" ? item.after : undefined;
      const isMove = item.type === "move" || (typeof item.movePath === "string" && item.movePath.trim().length > 0);
      const status: SnapshotFileDiff["status"] =
        item.type === "add" ? "added" : item.type === "delete" ? "deleted" : item.type ? "modified" : undefined;
      const srcRel = isMove ? normalizeWorkspaceRelPath(abs) : "";
      const hasItemPayload =
        status !== undefined || patch !== undefined || before !== undefined || after !== undefined ||
        typeof item.additions === "number" || typeof item.deletions === "number";
      if (hasItemPayload) {
        const counts = countDiffLines(patch, before, after);
        const entry: SnapshotFileDiff = {
          file,
          patch,
          before,
          after,
          status,
          movedFrom: srcRel && srcRel !== file ? srcRel : undefined,
          additions: typeof item.additions === "number" ? item.additions : counts.additions,
          deletions: typeof item.deletions === "number" ? item.deletions : counts.deletions,
        };
        if (isRealFileDiff(entry)) {
          list.push({ diff: enrich(entry), fullSnapshot: before !== undefined && after !== undefined, firstState: rawState, lastState: rawState });
        }
        continue;
      }
      const sessionDiff = matchDiff(file);
      if (sessionDiff && isRealFileDiff(sessionDiff)) {
        list.push({ diff: sessionDiff, fullSnapshot: false, firstState: rawState, lastState: rawState });
      }
    }
    if (list.length > 0) return list;
  }

  // 2. `apply_patch` input (`patchText` / `patch` / `diff`)
  const input = resolveToolInput(part);
  const rawPatchInput = [input.patchText, input.patch, input.diff].find(
    (v): v is string => typeof v === "string" && v.length > 0
  );
  if (rawPatchInput && (typeof input.patchText === "string" || (part.tool || "").toLowerCase() === "apply_patch")) {
    const parsed = (trackSessionDiffs
      ? parseApplyPatchText(rawPatchInput, diffSessionID)
      : untrack(() => parseApplyPatchText(rawPatchInput, diffSessionID))).filter(isRealFileDiff);
    if (parsed.length > 0) return parsed.map((diff) => ({ diff, fullSnapshot: false, firstState: rawState, lastState: rawState }));
  }

  // 3. Single file `edit` / `multiedit` / `write` / `patch` / `replace_file_content` / `write_to_file`
  const file = normalizeWorkspaceRelPath(primaryFile, diffSessionID);
  if (!file) return [];
  const patch = meta?.diff || meta?.patch || input.patch || input.diff;
  let chunksBefore: string | undefined;
  let chunksAfter: string | undefined;
  const chunkList =
    Array.isArray(input.ReplacementChunks) && input.ReplacementChunks.length > 0
      ? input.ReplacementChunks
      : Array.isArray(input.edits) && input.edits.length > 0
        ? input.edits
        : undefined;
  if (chunkList) {
    const bParts: string[] = [];
    const aParts: string[] = [];
    for (const ch of chunkList) {
      if (ch && typeof ch === "object") {
        const tb = normalizeToolDiffText(ch.TargetContent ?? ch.targetContent ?? ch.oldString ?? ch.old_string);
        const ta = normalizeToolDiffText(ch.ReplacementContent ?? ch.replacementContent ?? ch.newString ?? ch.new_string);
        if (typeof tb === "string") bParts.push(tb);
        if (typeof ta === "string") aParts.push(ta);
      }
    }
    if (bParts.length > 0 || aParts.length > 0) {
      chunksBefore = bParts.join("\n");
      chunksAfter = aParts.join("\n");
    }
  }
  const metaBefore = normalizeToolDiffText(meta?.filediff?.before);
  const metaAfter = normalizeToolDiffText(meta?.filediff?.after);
  const before = metaBefore ?? normalizeToolDiffText(
    input.oldString ?? input.old_string ?? input.TargetContent ?? input.targetContent ?? input.Target ?? chunksBefore
  );
  const after = metaAfter ?? normalizeToolDiffText(
    input.newString ?? input.new_string ?? input.ReplacementContent ?? input.replacementContent ??
      input.Replacement ?? input.Content ?? input.content ?? input.file_text ??
      input.CodeContent ?? input.codeContent ?? chunksAfter
  );
  const hasOwnPayload =
    typeof patch === "string" || typeof before === "string" || typeof after === "string" ||
    typeof meta?.filediff?.additions === "number" || typeof meta?.filediff?.deletions === "number";
  if (hasOwnPayload) {
    const counts = countDiffLines(
      typeof patch === "string" ? patch : undefined,
      typeof before === "string" ? before : undefined,
      typeof after === "string" ? after : undefined
    );
    const entry: SnapshotFileDiff = {
      file,
      patch: typeof patch === "string" ? patch : undefined,
      before: typeof before === "string" ? before : undefined,
      after: typeof after === "string" ? after : undefined,
      additions: meta?.filediff?.additions ?? counts.additions,
      deletions: meta?.filediff?.deletions ?? counts.deletions,
    };
    const fullSnapshot = metaBefore !== undefined && metaAfter !== undefined;
    return isRealFileDiff(entry) ? [{ diff: enrich(entry), fullSnapshot, firstState: rawState, lastState: rawState }] : [];
  }

  const sessionDiff = matchDiff(file);
  return sessionDiff && isRealFileDiff(sessionDiff) ? [{ diff: sessionDiff, fullSnapshot: false, firstState: rawState, lastState: rawState }] : [];
}

export function resolveToolFileDiffs(
  part: ToolPart,
  isEdit: boolean,
  primaryFile: string,
  fallbackSessionID?: string
): SnapshotFileDiff[] {
  return resolveToolFileDiffsTracked(part, isEdit, primaryFile, fallbackSessionID).map((item) => item.diff);
}

export function resolveToolFileDiff(
  part: ToolPart,
  isEdit: boolean,
  file: string
): SnapshotFileDiff | undefined {
  return resolveToolFileDiffs(part, isEdit, file)[0];
}

export function resolveToolFileDiagnostics(
  part: ToolPart,
  isEdit: boolean,
  file: string
): DiagnosticItem[] {
  if (!isEdit || !file) return [];
  const state = part.state;
  const metaDiag = state.status !== "pending" ? state.metadata?.diagnostics : undefined;
  if (metaDiag && typeof metaDiag === "object") {
    for (const [k, list] of Object.entries(metaDiag)) {
      if (
        (k === file || k.endsWith(`/${file}`) || file.endsWith(`/${k}`)) &&
        Array.isArray(list)
      ) {
        return list as DiagnosticItem[];
      }
    }
  }
  return [];
}

/**
 * Collects all unique modified files (with +/- counts and diff payloads) across an assistant turn cycle,
 * including completed edit/write/apply_patch calls, patch parts, and child subagent sessions.
 * Files without actual content modifications (`!isRealFileDiff`) or from failed/unfinished tool calls are excluded.
 */
export function collectCycleChangedFiles(
  cycleTurns: MessageTurn[],
  sessionID: string,
  options: { includeScratch?: boolean; trackSessionDiffs?: boolean } = {}
): SnapshotFileDiff[] {
  const byFile = new Map<string, TrackedFileDiff>();
  const patchFiles: string[] = [];
  const trackDiffs = options.trackSessionDiffs !== false;
  const hydration = trackDiffs ? undefined : { needsDiff: false };
  const recordDiff = (tracked: TrackedFileDiff) => {
    const norm = normalizeWorkspaceRelPath(tracked.diff.file);
    if (!norm || (!options.includeScratch && isSessionScratchFile(norm, sessionID))) return;
    const candidate = maybeUntrack(trackDiffs, () => enrichToolDiffMeta({ ...tracked.diff, file: norm }, sessionID));
    if (hydration && !candidate.patch && candidate.before === undefined && candidate.after === undefined) hydration.needsDiff = true;
    if (!isRealFileDiff(candidate)) return;
    const next: TrackedFileDiff = { ...tracked, diff: candidate };
    const prev = byFile.get(norm);
    if (!prev) { byFile.set(norm, next); return; }
    const merged = accumulateCycleFileDiff(prev, next);
    if (!merged) byFile.delete(norm);
    else byFile.set(norm, merged);
  };

  const visitedSessions = new Set<string>([sessionID]);
  const scanParts = (parts: MessagePart[], ownerSessionID: string) => {
    for (const p of parts) {
      if (p.type === "tool") {
        if (isTaskTool(p.tool)) {
          const childID = extractChildSubagentSessionId(p);
          if (childID && !visitedSessions.has(childID)) {
            visitedSessions.add(childID);
            ensureChildSubagentSessionLoaded(childID, ownerSessionID, p.state.status === "completed" || p.state.status === "error");
            for (const ct of workspace.messagesBySession[childID] ?? []) scanParts(ct.parts, childID);
          }
          continue;
        }
        if (p.state.status !== "completed" || !isEditingTool(p.tool)) continue;
        const primary = extractTargetFile(p) || "";
        for (const d of resolveToolFileDiffsTracked(p, true, primary, sessionID, trackDiffs, hydration)) recordDiff(d);
      } else if (p.type === "patch" && Array.isArray(p.files)) {
        for (const rawFile of p.files) {
          const norm = normalizeWorkspaceRelPath(rawFile);
          if (norm && !patchFiles.includes(norm)) patchFiles.push(norm);
        }
      }
    }
  };
  for (const step of cycleTurns) scanParts(step.parts, sessionID);

  // OpenCode `patch` parts snapshot the entire working tree, which in shared `local`
  // directories includes unrelated workspace changes. Only fall back to `patch` parts
  // when running in an isolated worktree and no editing tool parts were recorded.
  const needsPatchFallback = byFile.size === 0 && patchFiles.length > 0;
  const isIsolated = maybeUntrack(trackDiffs, () => workspace.worktreeBySession[sessionID]?.isolated);
  if (needsPatchFallback && isIsolated) {
    for (const norm of patchFiles) {
      const fromSession = maybeUntrack(trackDiffs, () => matchSessionDiff(sessionID, norm));
      if (fromSession && isRealFileDiff(fromSession)) {
        byFile.set(norm, { diff: { ...fromSession, file: norm }, fullSnapshot: false });
      } else if (hydration) {
        hydration.needsDiff = true;
      }
    }
  }
  if (hydration) {
    if (needsPatchFallback && untrack(() => workspace.worktreeBySession[sessionID]) === undefined) {
      void workspace.worktreeBySession[sessionID];
    }
    if (hydration.needsDiff) {
      const ownerID = untrack(() => resolveDiffOwnerSessionID(sessionID));
      const loaded = untrack(() => workspace.diffsBySession[ownerID]);
      if (loaded === undefined || (byFile.size === 0 && loaded.length === 0)) {
        void workspace.diffsBySession[ownerID];
      }
      if (untrack(() => workspace.worktreeDiffsBySession[ownerID]) === undefined) {
        void workspace.worktreeDiffsBySession[ownerID];
      }
    }
  }
  return Array.from(byFile.values(), (entry) => finalizeCycleFileDiff(entry).diff).filter(isRealFileDiff);
}

/**
 * Collects all unique modified files strictly from the latest user prompt cycle
 * of the active session (excluding unrelated workspace/historical git diffs).
 */
export function collectSessionChangedFiles(
  visibleTurns: MessageTurn[],
  sessionID: string
): SnapshotFileDiff[] {
  if (!sessionID || visibleTurns.length === 0) return [];
  const lastUserIdx = findTaskCycleStart(visibleTurns);
  const cycleTurns =
    lastUserIdx >= 0 ? visibleTurns.slice(lastUserIdx + 1) : visibleTurns;
  if (cycleTurns.length === 0) return [];
  return collectCycleChangedFiles(cycleTurns, sessionID);
}

export function deriveMarkdownDownloadFilename(
  text: string,
  sessionID?: string,
  dateStr = new Date().toISOString().slice(0, 10)
): string {
  const headingMatch = text.match(/^#{1,3}\s+(.+)$/m);
  const sessionTitle = sessionID
    ? workspace.sessions.find((s) => s.id === sessionID)?.title
    : "";
  const rawStem = (headingMatch?.[1] || sessionTitle || "")
    .replace(/\[([^\]]+)\]\([^)]*\)/g, "$1")
    .replace(/[*_`~#]/g, "")
    .replace(/[/\\?%*:|"<>]/g, "-")
    .replace(/\s+/g, "-")
    .replace(/-+/g, "-")
    .replace(/^[-.]+|[-.]+$/g, "")
    .slice(0, 48);
  const isGeneric =
    !rawStem ||
    /^(new[- ]session|untitled|\u65b0\u4f1a\u8bdd|\u672a\u547d\u540d\u4f1a\u8bdd)$/i.test(rawStem);
  const stem = isGeneric ? "hoxi-note" : rawStem;
  return `${stem}-${dateStr}.md`;
}
