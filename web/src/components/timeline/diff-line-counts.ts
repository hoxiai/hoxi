// web/src/components/timeline/diff-line-counts.ts
// Exact line-level net diff counting and cycle merging for full-file edit snapshots.
import type { SnapshotFileDiff } from "../../services/sse-types";

export interface TrackedFileDiff {
  diff: SnapshotFileDiff;
  fullSnapshot: boolean;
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
 * Merges consecutive edits to the same file within a task cycle.
 * When both edits carry contiguous full-file before/after snapshots (`prev.after === next.before`),
 * computes the net line diff from the initial `before` to the latest `after` instead of grossly
 * summing intermediate edit counts, and returns `null` when later edits completely revert earlier ones.
 */
export function mergeCycleFileDiff(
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
    const net = countNetTextDiffLines(mergedBefore, mergedAfter);
    if (net !== null) {
      return {
        fullSnapshot: true,
        diff: {
          ...prev.diff,
          ...next.diff,
          file: prev.diff.file,
          movedFrom,
          status,
          additions: net.additions,
          deletions: net.deletions,
          patch: undefined,
          stamp: undefined,
          before: mergedBefore,
          after: mergedAfter,
        },
      };
    }
  }

  return {
    fullSnapshot: false,
    diff: {
      ...prev.diff,
      ...next.diff,
      file: prev.diff.file,
      movedFrom: next.diff.movedFrom ?? prev.diff.movedFrom,
      status,
      additions: (prev.diff.additions ?? 0) + (next.diff.additions ?? 0),
      deletions: (prev.diff.deletions ?? 0) + (next.diff.deletions ?? 0),
      patch:
        prev.diff.patch && next.diff.patch && prev.diff.patch !== next.diff.patch
          ? `${prev.diff.patch.replace(/\n*$/, "\n")}${next.diff.patch.replace(/^---\s+a\/.*\n\+\+\+\s+b\/.*\n/, "")}`
          : next.diff.patch || prev.diff.patch,
      before: prev.diff.before ?? next.diff.before,
      after: next.diff.after ?? prev.diff.after,
    },
  };
}
