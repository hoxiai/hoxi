package cli

import (
	"fmt"
	"io"
	"strings"
	"unicode"
)

type editState struct {
	buf           []rune
	cursor        int
	histIdx       int    // -1 means live draft
	draft         []rune // saved unsaved buffer when browsing history
	usedFence     bool   // true when Enter opened a """ multi-line fence
	prevCursorRow int
	prevTotalRows int
}

func (st *editState) insertRune(r rune) {
	if len(st.buf) >= maxPromptRunes {
		return
	}
	st.buf = append(st.buf, 0)
	copy(st.buf[st.cursor+1:], st.buf[st.cursor:])
	st.buf[st.cursor] = r
	st.cursor++
}

func (st *editState) insertRunes(rs []rune) {
	if len(rs) == 0 {
		return
	}
	avail := maxPromptRunes - len(st.buf)
	if avail <= 0 {
		return
	}
	if len(rs) > avail {
		rs = rs[:avail]
	}
	next := make([]rune, len(st.buf)+len(rs))
	copy(next, st.buf[:st.cursor])
	copy(next[st.cursor:], rs)
	copy(next[st.cursor+len(rs):], st.buf[st.cursor:])
	st.buf = next
	st.cursor += len(rs)
}

func (st *editState) backspace() {
	if st.cursor <= 0 {
		return
	}
	copy(st.buf[st.cursor-1:], st.buf[st.cursor:])
	st.buf = st.buf[:len(st.buf)-1]
	st.cursor--
}

func (st *editState) deleteAtCursor() {
	if st.cursor >= len(st.buf) {
		return
	}
	copy(st.buf[st.cursor:], st.buf[st.cursor+1:])
	st.buf = st.buf[:len(st.buf)-1]
}

func (st *editState) lineBounds() (start, end int) {
	start = st.cursor
	for start > 0 && st.buf[start-1] != '\n' {
		start--
	}
	end = st.cursor
	for end < len(st.buf) && st.buf[end] != '\n' {
		end++
	}
	return start, end
}

func (st *editState) moveWordLeft() {
	for st.cursor > 0 && unicode.IsSpace(st.buf[st.cursor-1]) {
		st.cursor--
	}
	for st.cursor > 0 && !unicode.IsSpace(st.buf[st.cursor-1]) {
		st.cursor--
	}
}

func (st *editState) moveWordRight() {
	for st.cursor < len(st.buf) && !unicode.IsSpace(st.buf[st.cursor]) {
		st.cursor++
	}
	for st.cursor < len(st.buf) && unicode.IsSpace(st.buf[st.cursor]) {
		st.cursor++
	}
}

func (st *editState) deleteWordLeft() {
	orig := st.cursor
	st.moveWordLeft()
	if st.cursor < orig {
		copy(st.buf[st.cursor:], st.buf[orig:])
		st.buf = st.buf[:len(st.buf)-(orig-st.cursor)]
	}
}

func (st *editState) killToLineStart() {
	start, _ := st.lineBounds()
	if start == st.cursor {
		if st.cursor > 0 && st.buf[st.cursor-1] == '\n' {
			st.backspace()
		}
		return
	}
	copy(st.buf[start:], st.buf[st.cursor:])
	st.buf = st.buf[:len(st.buf)-(st.cursor-start)]
	st.cursor = start
}

func (st *editState) killToLineEnd() {
	_, end := st.lineBounds()
	if end == st.cursor {
		if st.cursor < len(st.buf) && st.buf[st.cursor] == '\n' {
			st.deleteAtCursor()
		}
		return
	}
	copy(st.buf[st.cursor:], st.buf[end:])
	st.buf = st.buf[:len(st.buf)-(end-st.cursor)]
}

func (st *editState) moveLineVertical(delta int) bool {
	start, end := st.lineBounds()
	col := st.cursor - start
	if delta < 0 {
		if start == 0 {
			return false // already on first line
		}
		prevEnd := start - 1
		prevStart := prevEnd
		for prevStart > 0 && st.buf[prevStart-1] != '\n' {
			prevStart--
		}
		target := prevStart + col
		if target > prevEnd {
			target = prevEnd
		}
		st.cursor = target
		return true
	}
	if end >= len(st.buf) {
		return false // already on last line
	}
	nextStart := end + 1
	nextEnd := nextStart
	for nextEnd < len(st.buf) && st.buf[nextEnd] != '\n' {
		nextEnd++
	}
	target := nextStart + col
	if target > nextEnd {
		target = nextEnd
	}
	st.cursor = target
	return true
}

func (e *lineEditor) moveCursorToBottom(st *editState) {
	if st.prevTotalRows > 0 {
		down := (st.prevTotalRows - 1) - st.prevCursorRow
		if down > 0 {
			_, _ = fmt.Fprintf(e.out, "\x1b[%dB", down)
		}
	}
}

func (e *lineEditor) finishRenderedBlock(st *editState) {
	e.moveCursorToBottom(st)
	_, _ = io.WriteString(e.out, "\n")
	st.prevCursorRow = 0
	st.prevTotalRows = 0
}

func (e *lineEditor) render(promptPrefix string, st *editState) {
	cols := e.columns()
	var sb strings.Builder

	// Return to the top-left of our previously rendered input block and clear it.
	if st.prevCursorRow > 0 {
		fmt.Fprintf(&sb, "\x1b[%dA", st.prevCursorRow)
	}
	sb.WriteString("\r\x1b[J")

	lines, curLine, curCol := splitRunesWithCursor(st.buf, st.cursor)

	startIdx := 0
	endIdx := len(lines)
	if len(lines) > maxVisibleEditLines {
		startIdx = curLine - maxVisibleEditLines/2
		if startIdx < 0 {
			startIdx = 0
		}
		endIdx = startIdx + maxVisibleEditLines
		if endIdx > len(lines) {
			endIdx = len(lines)
			startIdx = endIdx - maxVisibleEditLines
		}
	}

	promptW := visibleANSIWidth(promptPrefix)
	gutterPlain := continuationGutter
	gutterStyled := ansiDim + gutterPlain + ansiReset
	gutterW := displayWidthString(gutterPlain)

	totalRows := 0
	cursorRow := 0
	cursorCol := 0

	if startIdx > 0 {
		header := fmt.Sprintf("  … (%d lines above, %d total)", startIdx, len(lines))
		sb.WriteString(ansiDim + header + ansiReset + "\n")
		totalRows += visualRows(displayWidthString(header), cols)
	}

	for i := startIdx; i < endIdx; i++ {
		if i > startIdx {
			sb.WriteByte('\n')
		}
		prefix := gutterStyled
		prefixW := gutterW
		if i == 0 {
			prefix = promptPrefix
			prefixW = promptW
		}
		lineText := expandTabsForDisplay(lines[i])
		sb.WriteString(prefix)
		sb.WriteString(lineText)

		cursorIdx := -1
		if i == curLine {
			cursorIdx = curCol
		}
		rows, rowOff, colOff := measureWrappedLine(prefixW, lines[i], cursorIdx, cols)
		if i == curLine {
			cursorRow = totalRows + rowOff
			cursorCol = colOff
		}
		totalRows += rows
	}

	if endIdx < len(lines) {
		footer := fmt.Sprintf("  … (%d more lines, %d total)", len(lines)-endIdx, len(lines))
		sb.WriteString("\n" + ansiDim + footer + ansiReset)
		totalRows += visualRows(displayWidthString(footer), cols)
	}

	// Reposition cursor from the end of the rendered block back to (cursorRow, cursorCol).
	up := (totalRows - 1) - cursorRow
	if up > 0 {
		fmt.Fprintf(&sb, "\x1b[%dA", up)
	}
	sb.WriteByte('\r')
	if cursorCol > 0 {
		fmt.Fprintf(&sb, "\x1b[%dC", cursorCol)
	}

	_, _ = io.WriteString(e.out, sb.String())
	st.prevTotalRows = totalRows
	st.prevCursorRow = cursorRow
}

func splitRunesWithCursor(buf []rune, cursor int) ([][]rune, int, int) {
	if cursor < 0 {
		cursor = 0
	}
	if cursor > len(buf) {
		cursor = len(buf)
	}
	var lines [][]rune
	lineStart := 0
	curLine := 0
	curCol := 0
	for i, r := range buf {
		if i == cursor {
			curLine = len(lines)
			curCol = i - lineStart
		}
		if r == '\n' {
			lines = append(lines, buf[lineStart:i])
			lineStart = i + 1
		}
	}
	if cursor == len(buf) {
		curLine = len(lines)
		curCol = len(buf) - lineStart
	}
	lines = append(lines, buf[lineStart:])
	return lines, curLine, curCol
}

func hasOpenTripleQuoteFence(buf []rune) bool {
	s := strings.TrimLeft(string(buf), " \t")
	if !strings.HasPrefix(s, `"""`) {
		return false
	}
	rest := s[3:]
	return !strings.Contains(rest, `"""`)
}

func stripTripleQuoteFence(s string) string {
	trimmed := strings.TrimSpace(s)
	if len(trimmed) >= 6 && strings.HasPrefix(trimmed, `"""`) && strings.HasSuffix(trimmed, `"""`) {
		inner := trimmed[3 : len(trimmed)-3]
		return strings.Trim(inner, "\r\n")
	}
	return s
}

func finalizePromptText(s string) string {
	if strings.Contains(s, "\n") {
		if strings.TrimSpace(s) == "" {
			return ""
		}
		return strings.Trim(s, "\r\n")
	}
	return strings.TrimSpace(s)
}

func longestCommonPrefix(items []string) string {
	if len(items) == 0 {
		return ""
	}
	prefix := []rune(items[0])
	for _, s := range items[1:] {
		rs := []rune(s)
		n := len(prefix)
		if len(rs) < n {
			n = len(rs)
		}
		i := 0
		for i < n && prefix[i] == rs[i] {
			i++
		}
		prefix = prefix[:i]
		if len(prefix) == 0 {
			return ""
		}
	}
	return string(prefix)
}

func expandTabsForDisplay(rs []rune) string {
	var b strings.Builder
	b.Grow(len(rs))
	for _, r := range rs {
		if r == '\t' {
			b.WriteString("    ")
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func visibleANSIWidth(s string) int {
	w := 0
	inEsc := false
	for _, r := range s {
		if inEsc {
			if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || r == '~' {
				inEsc = false
			}
			continue
		}
		if r == 0x1b {
			inEsc = true
			continue
		}
		w += runeDisplayWidth(r)
	}
	return w
}

func displayWidthString(s string) int {
	w := 0
	for _, r := range s {
		w += runeDisplayWidth(r)
	}
	return w
}

func runeDisplayWidth(r rune) int {
	if r < 0x20 || r == 0x7f || unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) {
		return 0
	}
	if r >= 0x1100 && (r <= 0x115f ||
		r == 0x2329 || r == 0x232a ||
		(r >= 0x2e80 && r <= 0xa4cf && r != 0x303f) ||
		(r >= 0xac00 && r <= 0xd7a3) ||
		(r >= 0xf900 && r <= 0xfaff) ||
		(r >= 0xfe10 && r <= 0xfe19) ||
		(r >= 0xfe30 && r <= 0xfe6f) ||
		(r >= 0xff00 && r <= 0xff60) ||
		(r >= 0xffe0 && r <= 0xffe6) ||
		(r >= 0x1f300 && r <= 0x1faff) ||
		(r >= 0x20000 && r <= 0x3fffd)) {
		return 2
	}
	return 1
}

func visualRows(totalWidth, cols int) int {
	if cols <= 0 {
		cols = 80
	}
	if totalWidth <= 0 {
		return 1
	}
	return (totalWidth-1)/cols + 1
}

// measureWrappedLine simulates terminal auto-wrap cell-by-cell, including
// 2-column CJK/emoji boundary padding when a wide rune cannot fit in the last
// column of a row and wraps to column 0 of the next row.
func measureWrappedLine(prefixW int, rs []rune, cursorRuneIdx, cols int) (totalRows, curRow, curCol int) {
	if cols <= 0 {
		cols = 80
	}
	row := 0
	col := 0
	pendingWrap := false
	if prefixW > 0 {
		row = prefixW / cols
		col = prefixW % cols
		if col == 0 {
			row--
			col = cols
			pendingWrap = true
		}
	}

	recordCursor := func(atEnd bool) {
		if pendingWrap {
			if atEnd {
				curRow = row
				curCol = cols - 1
			} else {
				curRow = row + 1
				curCol = 0
			}
			return
		}
		curRow = row
		curCol = col
	}

	if cursorRuneIdx == 0 {
		recordCursor(len(rs) == 0)
	}
	for i, r := range rs {
		if r == '\t' {
			// Match expandTabsForDisplay (4 individual spaces) so a tab near
			// the right margin wraps cell-by-cell rather than jumping to the next row.
			for k := 0; k < 4; k++ {
				if pendingWrap {
					row++
					col = 0
					pendingWrap = false
				}
				col++
				if col >= cols {
					col = cols
					pendingWrap = true
				}
			}
			if i+1 == cursorRuneIdx {
				recordCursor(i+1 == len(rs))
			}
			continue
		}
		rw := runeDisplayWidth(r)
		if rw > 0 {
			if pendingWrap {
				row++
				col = 0
				pendingWrap = false
			}
			if col+rw > cols && col > 0 {
				row++
				col = 0
			}
			col += rw
			if col >= cols {
				col = cols
				pendingWrap = true
			}
		}
		if i+1 == cursorRuneIdx {
			recordCursor(i+1 == len(rs))
		}
	}
	return row + 1, curRow, curCol
}
