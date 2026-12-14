package runner

import (
	"errors"
	"fmt"
	"strings"
)

const (
	turnUndoMaxMyersDistance = 4000
	turnUndoHunkContextLines = 3
)

type undoEditOpKind int

const (
	undoOpEqual undoEditOpKind = iota
	undoOpDelete
	undoOpInsert
)

type undoEditOp struct {
	kind undoEditOpKind
	line string
}

type undoDiffHunk struct {
	contextBefore []string
	beforeLines   []string
	afterLines    []string
	contextAfter  []string
}

var (
	errTurnUndoTooLarge        = errors.New("diff exceeds bounded edit distance for surgical undo")
	errTurnUndoContentMismatch = errors.New("file content has changed in overlapping lines since this turn")
	errTurnUndoAmbiguousMatch  = errors.New("multiple identical locations match this hunk; refusing to guess")
	errTurnUndoOverlapConflict = errors.New("reverse hunks overlap in the current file; refusing to guess")
)

// splitLinesExact splits text into lines while keeping each line's exact
// terminator (\r\n or \n) so rejoining with strings.Join preserves bytes 1:1.
func splitLinesExact(text string) []string {
	if text == "" {
		return nil
	}
	var lines []string
	start := 0
	for i := 0; i < len(text); i++ {
		if text[i] == '\n' {
			lines = append(lines, text[start:i+1])
			start = i + 1
		}
	}
	if start < len(text) {
		lines = append(lines, text[start:])
	}
	return lines
}

// computeMyersLineEdits computes a shortest line edit script from before -> after
// using Myers O(ND) with a bounded edit distance. Fails closed when the diff is
// larger than maxDist.
func computeMyersLineEdits(before, after []string, maxDist int) ([]undoEditOp, error) {
	prefix := 0
	for prefix < len(before) && prefix < len(after) && before[prefix] == after[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(before)-prefix && suffix < len(after)-prefix &&
		before[len(before)-1-suffix] == after[len(after)-1-suffix] {
		suffix++
	}

	midA := before[prefix : len(before)-suffix]
	midB := after[prefix : len(after)-suffix]
	n := len(midA)
	m := len(midB)

	ops := make([]undoEditOp, 0, len(before)+len(after))
	for i := 0; i < prefix; i++ {
		ops = append(ops, undoEditOp{kind: undoOpEqual, line: before[i]})
	}

	if n == 0 {
		for _, ln := range midB {
			ops = append(ops, undoEditOp{kind: undoOpInsert, line: ln})
		}
	} else if m == 0 {
		for _, ln := range midA {
			ops = append(ops, undoEditOp{kind: undoOpDelete, line: ln})
		}
	} else {
		limit := n + m
		if limit > maxDist {
			limit = maxDist
		}
		offset := limit
		v := make([]int32, 2*limit+1)
		// Store only the active frontier [-d+1 .. +d-1] per step (2*d-1 int32s)
		// instead of cloning the entire 2*limit+1 array every iteration.
		trace := make([][]int32, 0, 64)
		foundD := -1

		for d := 0; d <= limit; d++ {
			if d == 0 {
				trace = append(trace, nil)
			} else {
				span := 2*d - 1
				snap := make([]int32, span)
				copy(snap, v[offset-(d-1):offset+(d-1)+1])
				trace = append(trace, snap)
			}
			for k := -d; k <= d; k += 2 {
				var x int
				if k == -d || (k != d && v[offset+k-1] < v[offset+k+1]) {
					x = int(v[offset+k+1])
				} else {
					x = int(v[offset+k-1]) + 1
				}
				y := x - k
				for x < n && y < m && midA[x] == midB[y] {
					x++
					y++
				}
				v[offset+k] = int32(x)
				if x >= n && y >= m {
					foundD = d
					break
				}
			}
			if foundD >= 0 {
				break
			}
		}
		if foundD < 0 {
			return nil, errTurnUndoTooLarge
		}

		// Backtrack through saved compact Myers frontier snapshots.
		rev := make([]undoEditOp, 0, n+m)
		x, y := n, m
		for d := foundD; d > 0; d-- {
			prevV := trace[d]
			base := d - 1
			k := x - y
			var prevK int
			if k == -d || (k != d && prevV[base+k-1] < prevV[base+k+1]) {
				prevK = k + 1
			} else {
				prevK = k - 1
			}
			prevX := int(prevV[base+prevK])
			prevY := prevX - prevK
			for x > prevX && y > prevY {
				rev = append(rev, undoEditOp{kind: undoOpEqual, line: midA[x-1]})
				x--
				y--
			}
			if x == prevX {
				rev = append(rev, undoEditOp{kind: undoOpInsert, line: midB[prevY]})
			} else {
				rev = append(rev, undoEditOp{kind: undoOpDelete, line: midA[prevX]})
			}
			x, y = prevX, prevY
		}
		for x > 0 && y > 0 {
			rev = append(rev, undoEditOp{kind: undoOpEqual, line: midA[x-1]})
			x--
			y--
		}
		for i := len(rev) - 1; i >= 0; i-- {
			ops = append(ops, rev[i])
		}
	}

	for i := len(before) - suffix; i < len(before); i++ {
		ops = append(ops, undoEditOp{kind: undoOpEqual, line: before[i]})
	}
	return ops, nil
}

// extractDiffHunks converts a before -> after pair into context-anchored hunks.
func extractDiffHunks(before, after string, contextLines int) ([]undoDiffHunk, int, int, error) {
	if before == after {
		return nil, 0, 0, nil
	}
	if contextLines < 0 {
		contextLines = 0
	}
	aLines := splitLinesExact(before)
	bLines := splitLinesExact(after)
	ops, err := computeMyersLineEdits(aLines, bLines, turnUndoMaxMyersDistance)
	if err != nil {
		return nil, 0, 0, err
	}

	additions, deletions := 0, 0
	for _, op := range ops {
		switch op.kind {
		case undoOpInsert:
			additions++
		case undoOpDelete:
			deletions++
		}
	}

	type opRange struct{ start, end int }
	var changeRanges []opRange
	i := 0
	for i < len(ops) {
		if ops[i].kind == undoOpEqual {
			i++
			continue
		}
		start := i
		for i < len(ops) && ops[i].kind != undoOpEqual {
			i++
		}
		changeRanges = append(changeRanges, opRange{start: start, end: i})
	}
	if len(changeRanges) == 0 {
		return nil, 0, 0, nil
	}

	// Merge adjacent change ranges separated by <= 2*contextLines equal lines.
	merged := []opRange{changeRanges[0]}
	for _, r := range changeRanges[1:] {
		last := &merged[len(merged)-1]
		if r.start-last.end <= 2*contextLines {
			last.end = r.end
		} else {
			merged = append(merged, r)
		}
	}

	hunks := make([]undoDiffHunk, 0, len(merged))
	for _, r := range merged {
		ctxStart := r.start - contextLines
		if ctxStart < 0 {
			ctxStart = 0
		}
		ctxEnd := r.end + contextLines
		if ctxEnd > len(ops) {
			ctxEnd = len(ops)
		}
		var h undoDiffHunk
		for j := ctxStart; j < r.start; j++ {
			h.contextBefore = append(h.contextBefore, ops[j].line)
		}
		for j := r.start; j < r.end; j++ {
			switch ops[j].kind {
			case undoOpEqual:
				h.beforeLines = append(h.beforeLines, ops[j].line)
				h.afterLines = append(h.afterLines, ops[j].line)
			case undoOpDelete:
				h.beforeLines = append(h.beforeLines, ops[j].line)
			case undoOpInsert:
				h.afterLines = append(h.afterLines, ops[j].line)
			}
		}
		for j := r.end; j < ctxEnd; j++ {
			h.contextAfter = append(h.contextAfter, ops[j].line)
		}
		hunks = append(hunks, h)
	}
	return hunks, additions, deletions, nil
}

func matchLineSubslice(haystack, needle []string) []int {
	if len(needle) == 0 {
		return nil
	}
	if len(needle) > len(haystack) {
		return nil
	}
	var matches []int
	limit := len(haystack) - len(needle)
	for i := 0; i <= limit; i++ {
		ok := true
		for j := 0; j < len(needle); j++ {
			if haystack[i+j] != needle[j] {
				ok = false
				break
			}
		}
		if ok {
			matches = append(matches, i)
		}
	}
	return matches
}

// reverseApplySnapshotEdit undoes a single (before -> after) transformation on
// current. When current == after, it returns before directly; otherwise it
// extracts Myers hunks and applies each reverse hunk strictly when it matches
// a single unambiguous context-anchored location.
func reverseApplySnapshotEdit(current, before, after string) (string, string, error) {
	if before == after {
		return current, "", nil
	}
	if current == after {
		return before, "", nil
	}
	hunks, _, _, err := extractDiffHunks(before, after, turnUndoHunkContextLines)
	if err != nil {
		return "", "diff_too_large", err
	}
	return reverseApplyHunks(current, hunks)
}

func reverseApplyHunks(current string, hunks []undoDiffHunk) (string, string, error) {
	if len(hunks) == 0 {
		return current, "", nil
	}
	curLines := splitLinesExact(current)

	type plannedPatch struct {
		start       int
		end         int
		replacement []string
	}
	patches := make([]plannedPatch, 0, len(hunks))

	for _, h := range hunks {
		ctxBefore := h.contextBefore
		ctxAfter := h.contextAfter
		var matchIdx = -1
		var usedBefore, usedAfter []string

		// Try full context first; shrink symmetrically down to at least 1 context line
		// when context existed, so edits near (but not colliding with) the hunk still
		// resolve cleanly while pure ambiguous or overlapping edits fail closed.
		maxTrim := len(ctxBefore)
		if len(ctxAfter) > maxTrim {
			maxTrim = len(ctxAfter)
		}
		minContext := 0
		if len(ctxBefore) > 0 || len(ctxAfter) > 0 {
			minContext = 1
		}

		matched := false
		for trim := 0; trim <= maxTrim; trim++ {
			cb := ctxBefore
			if trim > 0 && len(cb) > 0 {
				drop := trim
				if drop > len(cb) {
					drop = len(cb)
				}
				cb = cb[drop:]
			}
			ca := ctxAfter
			if trim > 0 && len(ca) > 0 {
				keep := len(ca) - trim
				if keep < 0 {
					keep = 0
				}
				ca = ca[:keep]
			}
			if len(cb)+len(ca) < minContext {
				break
			}
			needle := make([]string, 0, len(cb)+len(h.afterLines)+len(ca))
			needle = append(needle, cb...)
			needle = append(needle, h.afterLines...)
			needle = append(needle, ca...)
			if len(needle) == 0 {
				continue
			}
			hits := matchLineSubslice(curLines, needle)
			if len(hits) == 1 {
				matchIdx = hits[0]
				usedBefore = cb
				usedAfter = ca
				matched = true
				break
			}
			if len(hits) > 1 {
				if trim == 0 {
					return "", "ambiguous_match", errTurnUndoAmbiguousMatch
				}
				// Shrinking context caused ambiguity — fail closed.
				return "", "ambiguous_match", errTurnUndoAmbiguousMatch
			}
		}
		if !matched {
			return "", "content_mismatch", errTurnUndoContentMismatch
		}
		start := matchIdx + len(usedBefore)
		end := start + len(h.afterLines)
		patches = append(patches, plannedPatch{
			start:       start,
			end:         end,
			replacement: h.beforeLines,
		})
		_ = usedAfter
	}

	// Ensure patches are strictly non-overlapping and sorted by start index.
	for i := 0; i < len(patches); i++ {
		for j := i + 1; j < len(patches); j++ {
			if patches[j].start < patches[i].start {
				patches[i], patches[j] = patches[j], patches[i]
			}
		}
	}
	for i := 1; i < len(patches); i++ {
		if patches[i].start < patches[i-1].end {
			return "", "overlap_conflict", errTurnUndoOverlapConflict
		}
	}

	// Apply in reverse order so earlier indices remain valid.
	out := append([]string(nil), curLines...)
	for i := len(patches) - 1; i >= 0; i-- {
		p := patches[i]
		next := make([]string, 0, len(out)-(p.end-p.start)+len(p.replacement))
		next = append(next, out[:p.start]...)
		next = append(next, p.replacement...)
		next = append(next, out[p.end:]...)
		out = next
	}
	return strings.Join(out, ""), "", nil
}

// reverseApplySnippetEdit reverses a single exact oldString -> newString edit
// when full file before/after snapshots were not recorded. Fails closed if
// newString is empty, missing, or appears more than once.
func reverseApplySnippetEdit(current, oldSnippet, newSnippet string) (string, string, error) {
	if oldSnippet == newSnippet {
		return current, "", nil
	}
	if newSnippet == "" {
		return "", "unsupported", fmt.Errorf("cannot safely locate pure deletion without full file snapshot")
	}
	first := strings.Index(current, newSnippet)
	if first < 0 {
		return "", "content_mismatch", errTurnUndoContentMismatch
	}
	if strings.Index(current[first+len(newSnippet):], newSnippet) >= 0 {
		return "", "ambiguous_match", errTurnUndoAmbiguousMatch
	}
	return current[:first] + oldSnippet + current[first+len(newSnippet):], "", nil
}
