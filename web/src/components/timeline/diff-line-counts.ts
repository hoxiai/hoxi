// web/src/components/timeline/diff-line-counts.ts
// Exact line-level net diff counting and cycle merging for full-file edit snapshots.
import type { SnapshotFileDiff } from "../../services/sse-types";
import { countDiffLines } from "./tool-card-helpers";

export interface TrackedFileDiff {
  diff: SnapshotFileDiff;
  fullSnapshot: boolean;
  /** Unwrapped first/last ToolPart state objects for GC-safe WeakMap net-diff memoization. */
  firstState?: object;
  lastState?: object;
  /** True while contiguous full-snapshot edits are deferred until finalization. */
  pendingNet?: boolean;
  grossAdditions?: number;
  grossDeletions?: number;
  grossPatch?: string;
}

interface NetDiffCacheEntry {
  before: string;
  after: string;
  result: { additions: number; deletions: number } | null;
}

// GC-safe two-level WeakMap keyed by unwrapped first/last tool state objects so
// repeated reactive evaluations of settled edit cycles never re-run Myers O(ND).
const netDiffByStates = new WeakMap<object, WeakMap<object, Map<string, NetDiffCacheEntry>>>();

function countNetTextDiffLinesCached(
  before: string,
  after: string,
  file: string,
  firstState?: object,
  lastState?: object
): { additions: number; deletions: number } | null {
  if (firstState && lastState) {
    const byLast = netDiffByStates.get(firstState);
    const byFile = byLast?.get(lastState);
    const hit = byFile?.get(file);
    if (hit && hit.before === before && hit.after === after) {
      return hit.result;
    }
    const result = countNetTextDiffLines(before, after);
    let inner = byLast;
    if (!inner) {
      inner = new WeakMap();
      netDiffByStates.set(firstState, inner);
    }
    let fileMap = inner.get(lastState);
    if (!fileMap) {
      fileMap = new Map();
      inner.set(lastState, fileMap);
    }
    fileMap.set(file, { before, after, result });
    return result;
  }
  return countNetTextDiffLines(before, after);
}

function combineGrossPatches(prevPatch?: string, nextPatch?: string): string | undefined {
  return prevPatch && nextPatch && prevPatch !== nextPatch
    ? `${prevPatch.replace(/\n*$/, "\n")}${nextPatch.replace(/^---\s+a\/.*\n\+\+\+\s+b\/.*\n/, "")}`
    : nextPatch || prevPatch;
}

const DEFAULT_MAX_EDIT_DISTANCE = 2000;

function splitLines(text: string, normalizeCRLF: boolean): string[] {
  if (!text) return [];
  const src = normalizeCRLF ? text.replace(/\r\n/g, "\n") : text;
  const lines: string[] = [];
  let start = 0;
  for (let i = 0; i < src.length; i++) {
    if (src.charCodeAt(i) === 10) {
      lines.push(src.slice(start, i + 1));
      start = i + 1;
    }
  }
  if (start < src.length) {
    lines.push(src.slice(start));
  }
  return lines;
}

function countLineSliceDiff(
  a: string[],
  b: string[],
  maxEditDistance: number
): { additions: number; deletions: number } | null {
  let prefix = 0;
  while (prefix < a.length && prefix < b.length && a[prefix] === b[prefix]) {
    prefix++;
  }
  let suffix = 0;
  while (
    suffix < a.length - prefix &&
    suffix < b.length - prefix &&
    a[a.length - 1 - suffix] === b[b.length - 1 - suffix]
  ) {
    suffix++;
  }

  const n = a.length - prefix - suffix;
  const m = b.length - prefix - suffix;
  if (n === 0) return { additions: m, deletions: 0 };
  if (m === 0) return { additions: 0, deletions: n };

  const maxD = Math.min(n + m, maxEditDistance);
  const offset = maxD;
  const v = new Int32Array(2 * maxD + 1);
  v.fill(-1);
  v[offset] = 0;

  for (let d = 1; d <= maxD; d++) {
    for (let k = -d; k <= d; k += 2) {
      let x = -1;
      if (k < d) {
        const downX = v[offset + k + 1];
        if (downX >= 0 && downX - k <= m) {
          x = downX;
        }
      }
      if (k > -d) {
        const prevX = v[offset + k - 1];
        if (prevX >= 0 && prevX < n) {
          const rightX = prevX + 1;
          if (rightX - k <= m && rightX > x) {
            x = rightX;
          }
        }
      }
      if (x < 0) {
        v[offset + k] = -1;
        continue;
      }
      let y = x - k;
      while (x < n && y < m && a[prefix + x] === b[prefix + y]) {
        x++;
        y++;
      }
      v[offset + k] = x;
      if (x === n && y === m) {
        return {
          additions: (d + m - n) >> 1,
          deletions: (d - m + n) >> 1,
        };
      }
    }
  }
  return null;
}

/**
 * Computes exact net line additions/deletions between two full-file text snapshots
 * via bounded forward Myers O(ND) shortest-edit-script distance.
 * Preserves trailing newline differences (EOF `\n` add/remove counts as +1/-1) and
 * reports pure CRLF<->LF conversions instead of collapsing them to +0/-0.
 * Returns null if the edit distance exceeds `maxEditDistance` so callers can fall back.
 */
export function countNetTextDiffLines(
  before: string,
  after: string,
  maxEditDistance = DEFAULT_MAX_EDIT_DISTANCE
): { additions: number; deletions: number } | null {
  if (before === after) return { additions: 0, deletions: 0 };

  const normalized = countLineSliceDiff(
    splitLines(before, true),
    splitLines(after, true),
    maxEditDistance
  );
  if (normalized !== null && normalized.additions === 0 && normalized.deletions === 0) {
    return countLineSliceDiff(
      splitLines(before, false),
      splitLines(after, false),
      maxEditDistance
    );
  }
  return normalized;
}

/**
 * Resolves any deferred contiguous full-snapshot Myers net diff once per file.
 */
export function finalizeCycleFileDiff(entry: TrackedFileDiff): TrackedFileDiff {
  if (!entry.pendingNet) return entry;
  const mergedBefore = entry.diff.before;
  const mergedAfter = entry.diff.after;
  if (typeof mergedBefore === "string" && typeof mergedAfter === "string") {
    const net = countNetTextDiffLinesCached(
      mergedBefore,
      mergedAfter,
      entry.diff.file,
      entry.firstState,
      entry.lastState
    );
    if (net !== null) {
      return {
        fullSnapshot: true,
        firstState: entry.firstState,
        lastState: entry.lastState,
        diff: {
          ...entry.diff,
          additions: net.additions,
          deletions: net.deletions,
          patch: undefined,
          stamp: undefined,
        },
      };
    }
  }
  return {
    fullSnapshot: false,
    firstState: entry.firstState,
    lastState: entry.lastState,
    diff: {
      ...entry.diff,
      additions: entry.grossAdditions ?? entry.diff.additions ?? 0,
      deletions: entry.grossDeletions ?? entry.diff.deletions ?? 0,
      patch: entry.grossPatch ?? entry.diff.patch,
    },
  };
}

/**
 * Accumulates consecutive edits to the same file within a task cycle without
 * running Myers O(ND) on intermediate states; callers invoke `finalizeCycleFileDiff`
 * once after scanning the cycle. Drops the file immediately if later edits revert
 * earlier ones so subsequent edits in the same cycle track cleanly.
 */
export function accumulateCycleFileDiff(
  prev: TrackedFileDiff,
  next: TrackedFileDiff
): TrackedFileDiff | null {
  const status: SnapshotFileDiff["status"] =
    prev.diff.status === "added" && next.diff.status !== "deleted"
      ? "added"
      : next.diff.status || prev.diff.status;
  const contiguousFullSnapshot =
    prev.fullSnapshot &&
    next.fullSnapshot &&
    typeof prev.diff.before === "string" &&
    typeof prev.diff.after === "string" &&
    typeof next.diff.before === "string" &&
    typeof next.diff.after === "string" &&
    prev.diff.after === next.diff.before;

  if (contiguousFullSnapshot) {
    const mergedBefore = prev.diff.before!;
    const mergedAfter = next.diff.after!;
    const movedFrom = next.diff.movedFrom ?? prev.diff.movedFrom;
    if (mergedBefore === mergedAfter && !movedFrom) {
      return null;
    }
    const grossAdditions = (prev.grossAdditions ?? prev.diff.additions ?? 0) + (next.diff.additions ?? 0);
    const grossDeletions = (prev.grossDeletions ?? prev.diff.deletions ?? 0) + (next.diff.deletions ?? 0);
    const grossPatch = combineGrossPatches(prev.grossPatch ?? prev.diff.patch, next.diff.patch);
    return {
      fullSnapshot: true,
      pendingNet: true,
      firstState: prev.firstState,
      lastState: next.lastState,
      grossAdditions,
      grossDeletions,
      grossPatch,
      diff: {
        ...prev.diff,
        ...next.diff,
        file: prev.diff.file,
        movedFrom,
        status,
        additions: grossAdditions,
        deletions: grossDeletions,
        patch: undefined,
        stamp: undefined,
        before: mergedBefore,
        after: mergedAfter,
      },
    };
  }

  const settledPrev = prev.pendingNet ? finalizeCycleFileDiff(prev) : prev;
  return {
    fullSnapshot: false,
    firstState: settledPrev.firstState,
    lastState: next.lastState,
    diff: {
      ...settledPrev.diff,
      ...next.diff,
      file: settledPrev.diff.file,
      movedFrom: next.diff.movedFrom ?? settledPrev.diff.movedFrom,
      status,
      additions: (settledPrev.diff.additions ?? 0) + (next.diff.additions ?? 0),
      deletions: (settledPrev.diff.deletions ?? 0) + (next.diff.deletions ?? 0),
      patch: combineGrossPatches(settledPrev.diff.patch, next.diff.patch),
      before: settledPrev.diff.before ?? next.diff.before,
      after: next.diff.after ?? settledPrev.diff.after,
    },
  };
}

/**
 * Merges consecutive edits to the same file within a task cycle and immediately
 * finalizes the net diff counts.
 */
export function mergeCycleFileDiff(
  prev: TrackedFileDiff,
  next: TrackedFileDiff
): TrackedFileDiff | null {
  const acc = accumulateCycleFileDiff(prev, next);
  return acc ? finalizeCycleFileDiff(acc) : null;
}

export function normalizeToolDiffText(raw: unknown): string | undefined {
  if (typeof raw !== "string") return undefined;
  const trimmed = raw.trim();
  if (!trimmed.startsWith('"')) {
    const truncIdx = raw.lastIndexOf("\n<truncated ");
    if (truncIdx >= 0 && raw.trimEnd().endsWith("bytes>")) {
      return raw.slice(0, truncIdx);
    }
    return raw;
  }
  try {
    const parsed = JSON.parse(trimmed);
    if (typeof parsed === "string") return parsed;
  } catch {
    const truncIdx = trimmed.lastIndexOf("<truncated ");
    if (truncIdx > 0 && trimmed.endsWith("bytes>")) {
      let prefix = trimmed.slice(0, truncIdx).replace(/[\r\n]+$/, "");
      let bs = 0;
      for (let i = prefix.length - 1; i >= 0 && prefix[i] === "\\"; i--) bs++;
      if (bs % 2 === 1) prefix = prefix.slice(0, -1);
      try {
        const parsed = JSON.parse(`${prefix}"`);
        if (typeof parsed === "string") return parsed;
      } catch {
        /* fall through */
      }
    }
  }
  return raw;
}

export function isRealFileDiff(d: SnapshotFileDiff | undefined): boolean {
  if (!d || !d.file) return false;
  if ((d.additions ?? 0) > 0 || (d.deletions ?? 0) > 0) return true;
  if (d.status === "added" || d.status === "deleted" || Boolean(d.movedFrom)) return true;
  if (typeof d.patch === "string" && d.patch.trim().length > 0) {
    const counts = countDiffLines(d.patch);
    return counts.additions > 0 || counts.deletions > 0;
  }
  if (typeof d.before === "string" && typeof d.after === "string") {
    return d.before !== d.after;
  }
  return false;
}
