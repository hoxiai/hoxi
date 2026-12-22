package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newRawTestEditor(input string, completer func(string) []string) (*lineEditor, *bytes.Buffer) {
	var out bytes.Buffer
	ed := newLineEditor(strings.NewReader(input), &out, completer)
	ed.rawTest = true
	return ed, &out
}

func TestLineEditorBracketedPastePreservesMultiLineAsSinglePrompt(t *testing.T) {
	pasted := "panic: nil pointer\r\ngoroutine 1 [running]:\n\tmain.run()\r\n\t\tmain.go:42"
	// Type prefix, Ctrl+J newline, bracketed paste, then Enter (\r).
	stream := "fix this stack trace:\n" + "\x1b[200~" + pasted + "\x1b[201~" + "\r"
	ed, _ := newRawTestEditor(stream, nil)

	got, err := ed.ReadPrompt("❯ ")
	if err != nil {
		t.Fatalf("ReadPrompt failed: %v", err)
	}
	want := "fix this stack trace:\npanic: nil pointer\ngoroutine 1 [running]:\n\tmain.run()\n\t\tmain.go:42"
	if got != want {
		t.Fatalf("prompt mismatch:\ngot:  %q\nwant: %q", got, want)
	}

	// Ensure EOF after the single prompt (paste did NOT split into multiple turns).
	if _, err := ed.ReadPrompt("❯ "); !errors.Is(err, io.EOF) {
		t.Fatalf("expected io.EOF after single pasted prompt, got err=%v", err)
	}

	// Pasted triple-quoted Python snippet must be preserved verbatim (not fence-stripped).
	pyPaste := "\"\"\"\nmodule docstring\n\"\"\""
	ed2, _ := newRawTestEditor("\x1b[200~"+pyPaste+"\x1b[201~\r", nil)
	gotPy, err := ed2.ReadPrompt("❯ ")
	if err != nil {
		t.Fatalf("ReadPrompt python paste failed: %v", err)
	}
	if gotPy != pyPaste {
		t.Fatalf("expected pasted triple quotes to remain intact, got %q want %q", gotPy, pyPaste)
	}
}

func TestLineEditorCursorEditingShortcutsAndCJK(t *testing.T) {
	// Type "修复 auth 漏洞", move Left 3 runes (before " 漏洞"), insert " token",
	// move Home, insert "请", move End, add "!", submit.
	stream := "修复 auth 漏洞" +
		"\x1b[D\x1b[D\x1b[D" + " token" +
		"\x01" + "请" +
		"\x05" + "!" + "\r"
	ed, _ := newRawTestEditor(stream, nil)
	got, err := ed.ReadPrompt("❯ ")
	if err != nil {
		t.Fatalf("ReadPrompt failed: %v", err)
	}
	want := "请修复 auth token 漏洞!"
	if got != want {
		t.Fatalf("CJK cursor edit mismatch: got %q, want %q", got, want)
	}

	// Ctrl+W deletes previous word, Ctrl+K deletes to end, Delete (\x1b[3~) deletes at cursor,
	// Alt+Left jumps word left, Ctrl+U deletes to start of line.
	stream2 := "alpha beta gamma" +
		"\x17" + // delete "gamma" -> "alpha beta "
		"\x1b[1;3D" + // Alt+Left -> before "beta "
		"\x1b[3~" + // Delete 'b' -> "alpha eta "
		"\x0b" + // Ctrl+K -> "alpha "
		"omega" +
		"\x1b[D\x1b[D\x1b[D\x1b[D\x1b[D" + // before "omega"
		"\x15" + // Ctrl+U -> "omega"
		"\r"
	ed2, _ := newRawTestEditor(stream2, nil)
	got2, err := ed2.ReadPrompt("❯ ")
	if err != nil {
		t.Fatalf("ReadPrompt shortcuts failed: %v", err)
	}
	if got2 != "omega" {
		t.Fatalf("shortcut edit mismatch: got %q, want %q", got2, "omega")
	}
}

func TestLineEditorMultiLineKeysAndVerticalNavigation(t *testing.T) {
	// Line 1 via Alt+Enter, Line 2 via Shift+Enter (CSI-u), Line 3 via trailing '\',
	// then Up twice to edit line 1 (must NOT jump into history!), then submit.
	stream := "line1\x1b\r" + // Alt+Enter
		"line2\x1b[13;2u" + // Shift+Enter CSI-u
		"line3\\\r" + // trailing backslash + Enter
		"line4" +
		"\x1b[A\x1b[A\x1b[A" + // Up 3 times to line 1
		"-edited" +
		"\x1b[B\x1b[B\x1b[B" + // Down 3 times to line 4
		"\r"
	ed, _ := newRawTestEditor(stream, nil)
	ed.AddHistory("older history entry")

	got, err := ed.ReadPrompt("❯ ")
	if err != nil {
		t.Fatalf("ReadPrompt multi-line failed: %v", err)
	}
	want := "line1-edited\nline2\nline3\nline4"
	if got != want {
		t.Fatalf("multi-line edit mismatch:\ngot:  %q\nwant: %q", got, want)
	}

	// Triple-quote multi-line fence in raw mode.
	edFence, _ := newRawTestEditor("\"\"\"\rfirst line\r  indented\r\"\"\"\r", nil)
	gotFence, err := edFence.ReadPrompt("❯ ")
	if err != nil {
		t.Fatalf("ReadPrompt fence failed: %v", err)
	}
	if gotFence != "first line\n  indented" {
		t.Fatalf("triple-quote fence mismatch: got %q", gotFence)
	}
}

func TestLineEditorHistoryNavigationPreservesDraft(t *testing.T) {
	// Prompt 1: "first", Prompt 2: "second", Prompt 3: type "my draft",
	// Up -> "second", Up -> "first", Down -> "second", Down -> "my draft", append " ok", Enter.
	stream := "first\r" +
		"second\r" +
		"my draft\x1b[A\x1b[A\x1b[B\x1b[B ok\r"
	ed, _ := newRawTestEditor(stream, nil)

	p1, err := ed.ReadPrompt("❯ ")
	if err != nil || p1 != "first" {
		t.Fatalf("p1=%q err=%v", p1, err)
	}
	p2, err := ed.ReadPrompt("❯ ")
	if err != nil || p2 != "second" {
		t.Fatalf("p2=%q err=%v", p2, err)
	}
	p3, err := ed.ReadPrompt("❯ ")
	if err != nil || p3 != "my draft ok" {
		t.Fatalf("p3=%q err=%v, want %q", p3, err, "my draft ok")
	}

	// Verify ring buffer cap.
	for i := 0; i < maxPromptHistory+25; i++ {
		ed.AddHistory(fmt.Sprintf("item-%d", i))
	}
	if len(ed.history) != maxPromptHistory {
		t.Fatalf("expected history capped at %d, got %d", maxPromptHistory, len(ed.history))
	}
}

func TestLineEditorTabCompletionSlashCommands(t *testing.T) {
	completer := func(prefix string) []string {
		var out []string
		for _, c := range builtinREPLSlashCommands {
			if strings.HasPrefix(c, prefix) {
				out = append(out, c)
			}
		}
		return out
	}

	// Unique match: /ls<Tab> -> /lsp
	ed, _ := newRawTestEditor("/ls\t\r", completer)
	got, err := ed.ReadPrompt("❯ ")
	if err != nil || got != "/lsp" {
		t.Fatalf("expected /lsp completion, got %q err=%v", got, err)
	}

	// Ambiguous common prefix: /se<Tab> -> /session, second <Tab> prints candidates.
	ed2, out2 := newRawTestEditor("/se\t\t\r", completer)
	got2, err := ed2.ReadPrompt("❯ ")
	if err != nil || got2 != "/session" {
		t.Fatalf("expected /session common prefix, got %q err=%v", got2, err)
	}
	if !strings.Contains(out2.String(), "/sessions") {
		t.Fatalf("expected ambiguous tab output to list /sessions, got %q", out2.String())
	}
}

func TestLineEditorCtrlCClearAndDoubleCtrlCExit(t *testing.T) {
	// Type partial text, Ctrl+C clears it, type actual prompt and submit.
	// Then on next prompt: first Ctrl+C shows hint, second Ctrl+C exits with io.EOF.
	stream := "abandoned\x03kept\r" + "\x03\x03"
	ed, out := newRawTestEditor(stream, nil)

	got, err := ed.ReadPrompt("❯ ")
	if err != nil || got != "kept" {
		t.Fatalf("expected Ctrl+C to clear buffer and accept 'kept', got %q err=%v", got, err)
	}
	if _, err := ed.ReadPrompt("❯ "); !errors.Is(err, io.EOF) {
		t.Fatalf("expected double Ctrl+C on empty prompt to return io.EOF, got err=%v", err)
	}
	if !strings.Contains(out.String(), "Press Ctrl+C again or Ctrl+D to exit") {
		t.Fatalf("expected double-Ctrl+C exit hint in output, got %q", out.String())
	}

	// Ctrl+D on empty prompt exits immediately; Ctrl+D on non-empty deletes at cursor.
	edD, _ := newRawTestEditor("ab\x1b[D\x04\r\x04", nil)
	gotD, err := edD.ReadPrompt("❯ ")
	if err != nil || gotD != "a" {
		t.Fatalf("expected Ctrl+D mid-line to delete 'b', got %q err=%v", gotD, err)
	}
	if _, err := edD.ReadPrompt("❯ "); !errors.Is(err, io.EOF) {
		t.Fatalf("expected Ctrl+D on empty line to return io.EOF, got err=%v", err)
	}
}

func TestLineEditorCookedNonTTYFallback(t *testing.T) {
	input := "hello \\\nworld\n\"\"\"\nline a\n  line b\n\"\"\"\nsingle\n"
	var out bytes.Buffer
	ed := newLineEditor(strings.NewReader(input), &out, nil)
	if ed.IsInteractiveTTY() {
		t.Fatal("strings.NewReader must not be detected as a TTY")
	}

	p1, err := ed.ReadPrompt("❯ ")
	if err != nil || p1 != "hello \nworld" {
		t.Fatalf("cooked backslash continuation failed: got %q err=%v", p1, err)
	}
	p2, err := ed.ReadPrompt("❯ ")
	if err != nil || p2 != "line a\n  line b" {
		t.Fatalf("cooked triple-quote fence failed: got %q err=%v", p2, err)
	}
	p3, err := ed.ReadPrompt("❯ ")
	if err != nil || p3 != "single" {
		t.Fatalf("cooked single line failed: got %q err=%v", p3, err)
	}
	if _, err := ed.ReadPrompt("❯ "); !errors.Is(err, io.EOF) {
		t.Fatalf("expected io.EOF at end of cooked stream, got err=%v", err)
	}
}

func TestRunREPLCtrlCAbortsActiveTurnOnlyAndKeepsREPLAlive(t *testing.T) {
	var (
		promptCount atomic.Int32
		abortCount  atomic.Int32
		turn1Ready  = make(chan struct{})
		turn1Once   sync.Once
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/hoxi/provider":
			_ = json.NewEncoder(w).Encode(map[string]any{"providers": []any{}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/hoxi/sessions":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":        "ses_repl_ctrlc",
				"directory": "/tmp/ws",
				"runtime":   "native",
				"title":     "Test",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/hoxi/sessions/ses_repl_ctrlc/abort":
			abortCount.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"aborted":true}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/hoxi/sessions/ses_repl_ctrlc/prompt":
			n := promptCount.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
			if n == 1 {
				turn1Once.Do(func() { close(turn1Ready) })
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/hoxi/event":
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			flusher.Flush()
			// Wait until this turn's prompt is posted.
			deadline := time.After(3 * time.Second)
			if promptCount.Load() == 0 {
				select {
				case <-turn1Ready:
				case <-r.Context().Done():
					return
				case <-deadline:
					return
				}
				// Turn 1: stay streaming until cancelled by Ctrl+C.
				_, _ = fmt.Fprint(w, "data: {\"type\":\"session.status\",\"properties\":{\"sessionID\":\"ses_repl_ctrlc\",\"status\":{\"type\":\"busy\"}}}\n\n")
				flusher.Flush()
				<-r.Context().Done()
				return
			}
			// Turn 2: complete normally after prompt 2 arrives.
			for promptCount.Load() < 2 {
				select {
				case <-r.Context().Done():
					return
				case <-time.After(10 * time.Millisecond):
				}
			}
			_, _ = fmt.Fprint(w, "data: {\"type\":\"message.part.updated\",\"properties\":{\"part\":{\"id\":\"prt_2\",\"sessionID\":\"ses_repl_ctrlc\",\"messageID\":\"msg_2\",\"type\":\"text\",\"text\":\"turn two ok\"}}}\n\n")
			_, _ = fmt.Fprint(w, "data: {\"type\":\"session.idle\",\"properties\":{\"sessionID\":\"ses_repl_ctrlc\"}}\n\n")
			flusher.Flush()
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var (
		sigMu sync.Mutex
		sigCh chan<- os.Signal
	)
	fakeSubscribe := func(ch chan<- os.Signal) func() {
		sigMu.Lock()
		sigCh = ch
		sigMu.Unlock()
		return func() {
			sigMu.Lock()
			sigCh = nil
			sigMu.Unlock()
		}
	}

	// Trigger Ctrl+C right after turn 1 starts streaming.
	go func() {
		select {
		case <-turn1Ready:
			time.Sleep(40 * time.Millisecond)
			sigMu.Lock()
			ch := sigCh
			sigMu.Unlock()
			if ch != nil {
				ch <- os.Interrupt
			}
		case <-time.After(4 * time.Second):
		}
	}()

	stdin := strings.NewReader("first long prompt\nsecond prompt\n/exit\n")
	var stdout, stderr bytes.Buffer
	client := NewClient(srv.URL, true)
	opts := Options{
		Runtime:     "native",
		Mode:        "build",
		SandboxMode: "local",
		Directory:   "/tmp/ws",
	}

	code := runREPL(context.Background(), client, opts, "", stdin, &stdout, &stderr, fakeSubscribe)
	if code != 0 {
		t.Fatalf("expected REPL to stay alive after turn interrupt and exit 0 on /exit, got code=%d stderr=%q", code, stderr.String())
	}
	if abortCount.Load() < 1 {
		t.Fatalf("expected Ctrl+C during turn 1 to trigger /abort on gateway, abortCount=%d", abortCount.Load())
	}
	if promptCount.Load() != 2 {
		t.Fatalf("expected REPL to execute turn 2 after turn 1 was interrupted, promptCount=%d", promptCount.Load())
	}
	if !strings.Contains(stderr.String(), "Interrupted.") {
		t.Fatalf("expected 'Interrupted.' notice on stderr, got %q", stderr.String())
	}
	if strings.Contains(stderr.String(), "context canceled") {
		t.Fatalf("expected clean interrupt message instead of raw context canceled error, got stderr=%q", stderr.String())
	}
	if !strings.Contains(stdout.String(), "turn two ok") {
		t.Fatalf("expected turn 2 output in stdout, got %q", stdout.String())
	}
}

func TestMeasureWrappedLineWideCJKAndBoundaryWraps(t *testing.T) {
	// Prompt width 9 on 10-col terminal + 1 wide CJK char (width 2):
	// wide char must wrap to row 1 cols 0..1, placing cursor at (row=1, col=2).
	rows, curRow, curCol := measureWrappedLine(9, []rune("中"), 1, 10)
	if rows != 2 || curRow != 1 || curCol != 2 {
		t.Fatalf("CJK wrap mismatch: got rows=%d cur=(%d,%d), want rows=2 cur=(1,2)", rows, curRow, curCol)
	}

	// Exact terminal-width boundary: prompt width 2 + "12345678" (8 cols = 10 total).
	rows, curRow, curCol = measureWrappedLine(2, []rune("12345678"), 8, 10)
	if rows != 1 || curRow != 0 || curCol != 9 {
		t.Fatalf("exact boundary end mismatch: got rows=%d cur=(%d,%d), want rows=1 cur=(0,9)", rows, curRow, curCol)
	}

	// Cursor placed before '9' (index 8 of "123456789") lands on row 1 col 0.
	rows, curRow, curCol = measureWrappedLine(2, []rune("123456789"), 8, 10)
	if rows != 2 || curRow != 1 || curCol != 0 {
		t.Fatalf("boundary mid-cursor mismatch: got rows=%d cur=(%d,%d), want rows=2 cur=(1,0)", rows, curRow, curCol)
	}
}
