package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const (
	maxPromptHistory     = 100
	maxPromptRunes       = 1 << 18 // 256K runes cap to prevent unbounded paste allocation
	maxVisibleEditLines  = 8
	bracketedPasteEnable = "\x1b[?2004h"
	bracketedPasteOff    = "\x1b[?2004l"
	continuationGutter   = "  · "
)

type fileBufReader struct {
	*bufio.Reader
	file *os.File
}

func (r *fileBufReader) underlyingFile() *os.File { return r.file }

// lineEditor provides an interactive terminal prompt with bracketed paste,
// multi-line editing, arrow/readline shortcuts, in-session history, and
// slash-command Tab completion, falling back cleanly to bufio.Reader when
// stdin is not a TTY.
type lineEditor struct {
	in          io.Reader
	inFile      *os.File
	out         io.Writer
	ttyFile     *os.File
	outFile     *os.File
	rawTest     bool // enables the raw VT100 engine directly on in during unit tests
	rawDisabled atomic.Bool
	cookedBR    *bufio.Reader
	completer   func(prefix string) []string

	history        []string
	lastEmptyCtrlC bool

	restoreMu     sync.Mutex
	activeRestore func()
}

func newLineEditor(in io.Reader, out io.Writer, completer func(prefix string) []string) *lineEditor {
	if out == nil {
		out = io.Discard
	}
	ed := &lineEditor{
		in:        in,
		out:       out,
		completer: completer,
	}
	if f, ok := in.(*os.File); ok {
		ed.inFile = f
		if isTTYFile(f) {
			ed.ttyFile = f
		}
	}
	if f, ok := out.(*os.File); ok && isTTYFile(f) {
		ed.outFile = f
	}
	if ed.ttyFile == nil {
		if br, ok := in.(*bufio.Reader); ok {
			ed.cookedBR = br
		} else if in != nil {
			ed.cookedBR = bufio.NewReaderSize(in, 64*1024)
		}
	}
	return ed
}

// TurnInputReader returns the io.Reader TurnRenderer should use while a turn is
// streaming (in cooked mode). Sharing cookedBR in non-TTY mode guarantees piped
// tests/scripts never lose buffered lines between prompts and approvals.
func (e *lineEditor) TurnInputReader() io.Reader {
	if e.cookedBR != nil {
		if e.inFile != nil {
			return &fileBufReader{Reader: e.cookedBR, file: e.inFile}
		}
		return e.cookedBR
	}
	return e.in
}

// IsInteractiveTTY reports whether the editor uses raw TTY mode.
func (e *lineEditor) IsInteractiveTTY() bool {
	return (e.ttyFile != nil && !e.rawDisabled.Load()) || e.rawTest
}

// RestoreTerminal safely restores terminal raw/paste state if active (for
// example on SIGTERM shutdown).
func (e *lineEditor) RestoreTerminal() {
	e.restoreMu.Lock()
	fn := e.activeRestore
	e.activeRestore = nil
	e.restoreMu.Unlock()
	if fn != nil {
		fn()
	}
}

func (e *lineEditor) setActiveRestore(fn func()) {
	e.restoreMu.Lock()
	e.activeRestore = fn
	e.restoreMu.Unlock()
}

// ResetInterruptHint clears the double-Ctrl+C exit latch (e.g. after a turn is
// interrupted and returns to the prompt).
func (e *lineEditor) ResetInterruptHint() {
	e.lastEmptyCtrlC = false
}

// AddHistory records a non-empty prompt in the in-memory ring buffer. Prompts
// are never written to disk to avoid leaking credentials or private snippets.
func (e *lineEditor) AddHistory(entry string) {
	trimmed := strings.TrimSpace(entry)
	if trimmed == "" {
		return
	}
	if n := len(e.history); n > 0 && e.history[n-1] == entry {
		return
	}
	e.history = append(e.history, entry)
	if len(e.history) > maxPromptHistory {
		copy(e.history, e.history[len(e.history)-maxPromptHistory:])
		e.history = e.history[:maxPromptHistory]
	}
}

// ReadPrompt displays promptPrefix and reads one logical prompt (which may span
// multiple lines via bracketed paste, Shift/Alt+Enter, trailing '\', or """).
// Returns io.EOF when the user exits cleanly (Ctrl+D, double Ctrl+C, or EOF).
func (e *lineEditor) ReadPrompt(promptPrefix string) (string, error) {
	return e.ReadPromptContext(context.Background(), promptPrefix)
}

// ReadPromptContext is like ReadPrompt but cancels cleanly when ctx is done
// (for example on SIGTERM while idle at the prompt).
func (e *lineEditor) ReadPromptContext(ctx context.Context, promptPrefix string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if e.rawTest {
		return e.readRawPrompt(ctx, e.in, nil, promptPrefix, false)
	}
	if e.ttyFile != nil && !e.rawDisabled.Load() {
		restoreRaw, err := enterRawTTY(e.ttyFile)
		if err == nil {
			var once sync.Once
			cleanup := func() {
				once.Do(func() {
					_, _ = io.WriteString(e.out, bracketedPasteOff)
					restoreRaw()
				})
			}
			_, _ = io.WriteString(e.out, bracketedPasteEnable)
			e.setActiveRestore(cleanup)
			defer func() {
				e.setActiveRestore(nil)
				cleanup()
			}()
			if err := ctx.Err(); err != nil {
				return "", err
			}
			return e.readRawPrompt(ctx, e.ttyFile, e.ttyFile, promptPrefix, true)
		}
		// Fallback to cooked mode if raw mode failed on this console.
		e.rawDisabled.Store(true)
		if e.cookedBR == nil {
			e.cookedBR = bufio.NewReaderSize(e.in, 64*1024)
		}
	}
	return e.readCookedPrompt(ctx, promptPrefix)
}

func (e *lineEditor) readCookedPrompt(ctx context.Context, promptPrefix string) (string, error) {
	if e.cookedBR == nil {
		return "", io.EOF
	}
	_, _ = io.WriteString(e.out, promptPrefix)

	var lines []string
	inFence := false
	for {
		if e.cookedBR.Buffered() == 0 && e.inFile != nil {
			if _, err := waitFileReadable(ctx, e.inFile, 0); err != nil {
				return "", err
			}
		} else if err := ctx.Err(); err != nil {
			return "", err
		}
		rawLine, readErr := e.cookedBR.ReadString('\n')
		if readErr != nil && len(rawLine) == 0 {
			if len(lines) > 0 {
				return finalizePromptText(strings.Join(lines, "\n")), nil
			}
			return "", io.EOF
		}
		trimmedNL := strings.TrimRight(rawLine, "\r\n")

		if !inFence && len(lines) == 0 && strings.HasPrefix(strings.TrimSpace(trimmedNL), `"""`) {
			rest := strings.TrimPrefix(strings.TrimSpace(trimmedNL), `"""`)
			if idx := strings.Index(rest, `"""`); idx >= 0 {
				return finalizePromptText(rest[:idx]), nil
			}
			inFence = true
			if rest != "" {
				lines = append(lines, rest)
			}
			if readErr != nil {
				return finalizePromptText(strings.Join(lines, "\n")), nil
			}
			_, _ = io.WriteString(e.out, ansiDim+continuationGutter+ansiReset)
			continue
		}

		if inFence {
			if strings.TrimSpace(trimmedNL) == `"""` {
				return finalizePromptText(strings.Join(lines, "\n")), nil
			}
			if strings.HasSuffix(trimmedNL, `"""`) {
				lines = append(lines, strings.TrimSuffix(trimmedNL, `"""`))
				return finalizePromptText(strings.Join(lines, "\n")), nil
			}
			lines = append(lines, trimmedNL)
			if readErr != nil {
				return finalizePromptText(strings.Join(lines, "\n")), nil
			}
			_, _ = io.WriteString(e.out, ansiDim+continuationGutter+ansiReset)
			continue
		}

		if strings.HasSuffix(trimmedNL, `\`) {
			lines = append(lines, strings.TrimSuffix(trimmedNL, `\`))
			if readErr != nil {
				return finalizePromptText(strings.Join(lines, "\n")), nil
			}
			_, _ = io.WriteString(e.out, ansiDim+continuationGutter+ansiReset)
			continue
		}

		lines = append(lines, trimmedNL)
		text := finalizePromptText(strings.Join(lines, "\n"))
		if text == "" && readErr != nil {
			return "", io.EOF
		}
		return text, nil
	}
}

type byteScanner struct {
	ctx    context.Context
	r      io.Reader
	file   *os.File
	hasBuf bool
	buf    byte
}

func (s *byteScanner) readByte() (byte, error) {
	if s.hasBuf {
		s.hasBuf = false
		return s.buf, nil
	}
	var b [1]byte
	for {
		if s.file != nil {
			ok, err := waitFileReadable(s.ctx, s.file, 0)
			if err != nil {
				return 0, err
			}
			if !ok {
				continue
			}
		} else if s.ctx != nil && s.ctx.Err() != nil {
			return 0, s.ctx.Err()
		}
		n, err := s.r.Read(b[:])
		if n == 1 {
			return b[0], nil
		}
		if err != nil {
			return 0, err
		}
	}
}

func (s *byteScanner) readByteTimeout(timeout time.Duration) (byte, bool, error) {
	if s.hasBuf {
		s.hasBuf = false
		return s.buf, true, nil
	}
	if s.file != nil {
		ok, err := waitFileReadable(s.ctx, s.file, timeout)
		if err != nil || !ok {
			return 0, false, err
		}
	}
	b, err := s.readByte()
	if err != nil {
		return 0, false, err
	}
	return b, true, nil
}

func (s *byteScanner) unreadByte(b byte) {
	s.buf = b
	s.hasBuf = true
}

func (s *byteScanner) readUTF8Rune(first byte) (rune, bool) {
	if first < 0x80 {
		return rune(first), true
	}
	var size int
	switch {
	case first&0xE0 == 0xC0:
		size = 2
	case first&0xF0 == 0xE0:
		size = 3
	case first&0xF8 == 0xF0:
		size = 4
	default:
		return 0, false
	}
	var raw [4]byte
	raw[0] = first
	for i := 1; i < size; i++ {
		b, err := s.readByte()
		if err != nil {
			return 0, false
		}
		if b&0xC0 != 0x80 {
			s.unreadByte(b)
			return 0, false
		}
		raw[i] = b
	}
	r, _ := utf8.DecodeRune(raw[:size])
	if r == utf8.RuneError {
		return 0, false
	}
	return r, true
}

func (e *lineEditor) columns() int {
	if e.outFile != nil {
		if c := ttyColumns(e.outFile); c >= 20 {
			return c
		}
	}
	if e.ttyFile != nil {
		if c := ttyColumns(e.ttyFile); c >= 20 {
			return c
		}
	}
	return 80
}

func (e *lineEditor) readRawPrompt(ctx context.Context, r io.Reader, file *os.File, promptPrefix string, isRealTTY bool) (string, error) {
	sc := &byteScanner{ctx: ctx, r: r, file: file}
	st := &editState{histIdx: -1}
	e.render(promptPrefix, st)

	for {
		b, err := sc.readByte()
		if err != nil {
			if errors.Is(err, io.EOF) {
				if len(st.buf) > 0 {
					e.finishRenderedBlock(st)
					text := finalizePromptText(string(st.buf))
					e.AddHistory(text)
					return text, nil
				}
				e.finishRenderedBlock(st)
				return "", io.EOF
			}
			return "", err
		}

		if b != 0x03 {
			e.lastEmptyCtrlC = false
		}

		switch b {
		case 0x03: // Ctrl+C
			if len(st.buf) > 0 {
				e.moveCursorToBottom(st)
				_, _ = io.WriteString(e.out, "^C\n")
				st = &editState{histIdx: -1}
				e.lastEmptyCtrlC = false
				e.render(promptPrefix, st)
				continue
			}
			if !e.lastEmptyCtrlC {
				e.lastEmptyCtrlC = true
				e.moveCursorToBottom(st)
				_, _ = fmt.Fprintf(e.out, "\n%s(Press Ctrl+C again or Ctrl+D to exit)%s\n", ansiDim, ansiReset)
				st = &editState{histIdx: -1}
				e.render(promptPrefix, st)
				continue
			}
			e.moveCursorToBottom(st)
			_, _ = io.WriteString(e.out, "\n")
			return "", io.EOF

		case 0x04: // Ctrl+D
			if len(st.buf) == 0 {
				e.moveCursorToBottom(st)
				_, _ = io.WriteString(e.out, "\n")
				return "", io.EOF
			}
			st.deleteAtCursor()
			e.render(promptPrefix, st)

		case '\n': // Ctrl+J inserts a literal newline (Enter sends '\r' in raw mode)
			st.insertRune('\n')
			e.render(promptPrefix, st)

		case '\r':
			if st.cursor == len(st.buf) && len(st.buf) > 0 && st.buf[len(st.buf)-1] == '\\' {
				st.backspace()
				st.insertRune('\n')
				e.render(promptPrefix, st)
				continue
			}
			if hasOpenTripleQuoteFence(st.buf) {
				st.usedFence = true
				st.insertRune('\n')
				e.render(promptPrefix, st)
				continue
			}
			e.finishRenderedBlock(st)
			rawText := string(st.buf)
			if st.usedFence {
				rawText = stripTripleQuoteFence(rawText)
			}
			text := finalizePromptText(rawText)
			if text != "" {
				e.AddHistory(text)
			}
			return text, nil

		case 0x7f, 0x08: // Backspace
			st.backspace()
			e.render(promptPrefix, st)

		case 0x01: // Ctrl+A (Home)
			start, _ := st.lineBounds()
			st.cursor = start
			e.render(promptPrefix, st)

		case 0x05: // Ctrl+E (End)
			_, end := st.lineBounds()
			st.cursor = end
			e.render(promptPrefix, st)

		case 0x02: // Ctrl+B (Left)
			if st.cursor > 0 {
				st.cursor--
				e.render(promptPrefix, st)
			}

		case 0x06: // Ctrl+F (Right)
			if st.cursor < len(st.buf) {
				st.cursor++
				e.render(promptPrefix, st)
			}

		case 0x15: // Ctrl+U
			st.killToLineStart()
			e.render(promptPrefix, st)

		case 0x0b: // Ctrl+K
			st.killToLineEnd()
			e.render(promptPrefix, st)

		case 0x17: // Ctrl+W
			st.deleteWordLeft()
			e.render(promptPrefix, st)

		case 0x0c: // Ctrl+L (clear screen)
			if isRealTTY {
				_, _ = io.WriteString(e.out, "\x1b[2J\x1b[H")
			}
			st.prevCursorRow = 0
			st.prevTotalRows = 0
			e.render(promptPrefix, st)

		case 0x09: // Tab
			e.handleTabComplete(promptPrefix, st)

		case 0x1b: // ESC sequence
			e.handleEscape(sc, promptPrefix, st)

		default:
			if b < 0x20 {
				continue // ignore other control bytes
			}
			rn, ok := sc.readUTF8Rune(b)
			if !ok {
				continue
			}
			st.insertRune(rn)
			e.render(promptPrefix, st)
		}
	}
}

func (e *lineEditor) handleEscape(sc *byteScanner, promptPrefix string, st *editState) {
	b1, ok, err := sc.readByteTimeout(35 * time.Millisecond)
	if err != nil || !ok {
		return
	}
	switch b1 {
	case '\r', '\n': // Alt+Enter inserts a newline
		st.insertRune('\n')
		e.render(promptPrefix, st)
	case 'b', 'B':
		st.moveWordLeft()
		e.render(promptPrefix, st)
	case 'f', 'F':
		st.moveWordRight()
		e.render(promptPrefix, st)
	case 0x7f, 0x08:
		st.deleteWordLeft()
		e.render(promptPrefix, st)
	case 'O': // SS3 (xterm application cursor keys)
		b2, ok2, err := sc.readByteTimeout(50 * time.Millisecond)
		if err != nil || !ok2 {
			return
		}
		e.handleNavKey(b2, "", promptPrefix, st)
	case '[': // CSI
		var params strings.Builder
		var final byte
		for i := 0; i < 32; i++ {
			c, okC, err := sc.readByteTimeout(50 * time.Millisecond)
			if err != nil || !okC {
				return
			}
			if c >= 0x40 && c <= 0x7e {
				final = c
				break
			}
			params.WriteByte(c)
		}
		if final == 0 {
			return
		}
		p := params.String()
		// Bracketed paste start: \x1b[200~
		if final == '~' && p == "200" {
			pasted := readBracketedPaste(sc)
			if len(pasted) > 0 {
				st.insertRunes(pasted)
				e.render(promptPrefix, st)
			}
			return
		}
		if final == '~' && p == "201" {
			return
		}
		// CSI-u / modifyOtherKeys Shift+Enter, Alt+Enter, Ctrl+Enter
		if (final == 'u' && (p == "13;2" || p == "13;3" || p == "13;5")) ||
			(final == '~' && (p == "27;2;13" || p == "27;3;13" || p == "27;5;13")) {
			st.insertRune('\n')
			e.render(promptPrefix, st)
			return
		}
		if final == '~' {
			switch p {
			case "3":
				st.deleteAtCursor()
				e.render(promptPrefix, st)
			case "1", "7":
				start, _ := st.lineBounds()
				st.cursor = start
				e.render(promptPrefix, st)
			case "4", "8":
				_, end := st.lineBounds()
				st.cursor = end
				e.render(promptPrefix, st)
			}
			return
		}
		e.handleNavKey(final, p, promptPrefix, st)
	default:
		// Bare Esc followed by ordinary typing: push the non-escape byte back.
		sc.unreadByte(b1)
	}
}

func (e *lineEditor) handleNavKey(final byte, params, promptPrefix string, st *editState) {
	isWordMod := params == "1;3" || params == "1;5" || params == "1;9"
	switch final {
	case 'A': // Up
		if st.moveLineVertical(-1) {
			e.render(promptPrefix, st)
			return
		}
		e.historyPrev(st)
		e.render(promptPrefix, st)
	case 'B': // Down
		if st.moveLineVertical(1) {
			e.render(promptPrefix, st)
			return
		}
		e.historyNext(st)
		e.render(promptPrefix, st)
	case 'C': // Right
		if isWordMod {
			st.moveWordRight()
		} else if st.cursor < len(st.buf) {
			st.cursor++
		}
		e.render(promptPrefix, st)
	case 'D': // Left
		if isWordMod {
			st.moveWordLeft()
		} else if st.cursor > 0 {
			st.cursor--
		}
		e.render(promptPrefix, st)
	case 'H': // Home
		start, _ := st.lineBounds()
		st.cursor = start
		e.render(promptPrefix, st)
	case 'F': // End
		_, end := st.lineBounds()
		st.cursor = end
		e.render(promptPrefix, st)
	}
}

func (e *lineEditor) historyPrev(st *editState) {
	if len(e.history) == 0 {
		return
	}
	if st.histIdx == -1 {
		st.draft = append([]rune(nil), st.buf...)
		st.histIdx = len(e.history) - 1
	} else if st.histIdx > 0 {
		st.histIdx--
	} else {
		return
	}
	st.buf = []rune(e.history[st.histIdx])
	st.cursor = len(st.buf)
}

func (e *lineEditor) historyNext(st *editState) {
	if st.histIdx == -1 {
		return
	}
	if st.histIdx+1 < len(e.history) {
		st.histIdx++
		st.buf = []rune(e.history[st.histIdx])
		st.cursor = len(st.buf)
		return
	}
	st.histIdx = -1
	st.buf = append([]rune(nil), st.draft...)
	st.cursor = len(st.buf)
}

func (e *lineEditor) handleTabComplete(promptPrefix string, st *editState) {
	if e.completer == nil || len(st.buf) == 0 || st.buf[0] != '/' || st.cursor != len(st.buf) {
		return
	}
	prefix := string(st.buf)
	if strings.ContainsAny(prefix, " \t\n") {
		return
	}
	matches := e.completer(prefix)
	if len(matches) == 0 {
		return
	}
	sort.Strings(matches)
	if len(matches) == 1 {
		st.buf = []rune(matches[0])
		st.cursor = len(st.buf)
		e.render(promptPrefix, st)
		return
	}
	lcp := longestCommonPrefix(matches)
	if len(lcp) > len(prefix) {
		st.buf = []rune(lcp)
		st.cursor = len(st.buf)
		e.render(promptPrefix, st)
		return
	}
	// Multiple matches sharing current prefix: display options cleanly and redraw.
	e.moveCursorToBottom(st)
	_, _ = fmt.Fprintf(e.out, "\n%s%s%s\n", ansiDim, strings.Join(matches, "  "), ansiReset)
	st.prevCursorRow = 0
	st.prevTotalRows = 0
	e.render(promptPrefix, st)
}

func readBracketedPaste(sc *byteScanner) []rune {
	const endSeq = "\x1b[201~"
	var out []rune
	matched := 0
	pendingCR := false

	flushCR := func() {
		if pendingCR {
			if len(out) < maxPromptRunes {
				out = append(out, '\n')
			}
			pendingCR = false
		}
	}

	for {
		b, err := sc.readByte()
		if err != nil {
			flushCR()
			return out
		}
		if b == endSeq[matched] {
			matched++
			if matched == len(endSeq) {
				flushCR()
				return out
			}
			continue
		}
		if matched > 0 {
			// Emit the partial prefix we buffered (skipping leading ESC if control).
			partial := endSeq[:matched]
			matched = 0
			for i := 0; i < len(partial); i++ {
				if partial[i] >= 0x20 && len(out) < maxPromptRunes {
					flushCR()
					out = append(out, rune(partial[i]))
				}
			}
			if b == endSeq[0] {
				matched = 1
				continue
			}
		}
		if b == '\r' {
			flushCR()
			pendingCR = true
			continue
		}
		if b == '\n' {
			pendingCR = false
			if len(out) < maxPromptRunes {
				out = append(out, '\n')
			}
			continue
		}
		flushCR()
		if b == '\t' {
			if len(out) < maxPromptRunes {
				out = append(out, '\t')
			}
			continue
		}
		if b < 0x20 {
			continue
		}
		rn, ok := sc.readUTF8Rune(b)
		if ok && len(out) < maxPromptRunes {
			out = append(out, rn)
		}
	}
}
