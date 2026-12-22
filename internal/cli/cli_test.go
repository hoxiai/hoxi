package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hoxiai/hoxi/internal/runner"
)

func TestShouldHandleAndIsServeCommand(t *testing.T) {
	noEnv := func(string) string { return "" }

	// macOS .app bundle launch without CLI subcommands -> Desktop GUI (false)
	if ShouldHandle([]string{"/Applications/Hoxi.app/Contents/MacOS/Hoxi"}, noEnv) {
		t.Fatal("expected .app bundle launch with no args to start desktop GUI, not CLI")
	}
	if ShouldHandle([]string{"/Applications/Hoxi.app/Contents/MacOS/Hoxi", "-psn_0_12345"}, noEnv) {
		t.Fatal("expected macOS LaunchServices -psn_ argument to start desktop GUI")
	}

	// wails dev -> Desktop GUI (false)
	if ShouldHandle([]string{"hoxi"}, func(k string) string {
		if k == "devserver" {
			return "127.0.0.1:34115"
		}
		return ""
	}) {
		t.Fatal("expected wails devserver env to start desktop GUI")
	}

	// Bare `hoxi` in terminal -> CLI (true)
	if !ShouldHandle([]string{"/usr/local/bin/hoxi"}, noEnv) {
		t.Fatal("expected /usr/local/bin/hoxi to enter interactive CLI")
	}
	if !ShouldHandle([]string{"hoxi"}, noEnv) {
		t.Fatal("expected bare hoxi to enter interactive CLI")
	}

	// Positional prompt or subcommands -> CLI (true)
	for _, args := range [][]string{
		{"/Applications/Hoxi.app/Contents/MacOS/Hoxi", "run", "fix bug"},
		{"hoxi", "fix the login validation"},
		{"hoxi", "open"},
		{"hoxi", "handoff"},
		{"hoxi", "worktree", "list"},
		{"hoxi", "sessions"},
		{"hoxi", "-r", "claude"},
	} {
		if !ShouldHandle(args, noEnv) {
			t.Fatalf("expected ShouldHandle(%v) to be true", args)
		}
	}

	// Windows protocol activation (`Hoxi.exe "hoxi://…"`) belongs to the desktop
	// app; the login callback token must never become a model prompt.
	for _, args := range [][]string{
		{`C:\Users\me\AppData\Local\Programs\Hoxi\Hoxi.exe`, "hoxi://auth-callback/?handoff=abc&state=def"},
		{`C:\Users\me\AppData\Local\Programs\Hoxi\hoxi.exe`, "HOXI://session/ses_abc123"},
		{"hoxi", " hoxi://open?session=ses_abc123"},
		{`C:\Users\me\AppData\Local\Programs\Hoxi\Hoxi.exe`, "--allow-remote", "hoxi://auth-callback/?handoff=abc&state=def"},
		// Windows desktop launch artifacts (blank arg, OS slash switch, Squirrel flag,
		// dropped folder path, or lowercased installed desktop exe) must open the GUI
		// instead of silently spawning a one-shot "Hoxi Native Session".
		{`C:\Users\me\AppData\Local\Programs\Hoxi\Hoxi.exe`},
		{`C:\Users\me\AppData\Local\Programs\Hoxi\hoxi.exe`},
		{`C:\Users\me\AppData\Local\Programs\Hoxi\Hoxi.exe`, ""},
		{`C:\Users\me\AppData\Local\Programs\Hoxi\Hoxi.exe`, "   "},
		{`C:\Users\me\AppData\Local\Programs\Hoxi\Hoxi.exe`, "/S"},
		{`C:\Users\me\AppData\Local\Programs\Hoxi\Hoxi.exe`, "/minimized"},
		{`C:\Users\me\AppData\Local\Programs\Hoxi\Hoxi.exe`, "/prefetch:1"},
		{`C:\Users\me\AppData\Local\Programs\Hoxi\Hoxi.exe`, "--squirrel-firstrun"},
		{`C:\Users\me\AppData\Local\Programs\Hoxi\Hoxi.exe`, `C:\Users\me\repo`},
		{`C:\Users\me\AppData\Local\Programs\Hoxi\Hoxi.exe`, `\\fileserver\share\repo`},
	} {
		if ShouldHandle(args, noEnv) {
			t.Fatalf("expected desktop launch %v to open the desktop app, not the CLI", args)
		}
	}

	// Explicit subcommands and CLI flags on Hoxi.exe still enter CLI mode.
	for _, args := range [][]string{
		{`C:\Users\me\AppData\Local\Programs\Hoxi\Hoxi.exe`, "run", "fix bug"},
		{`C:\Users\me\AppData\Local\Programs\Hoxi\Hoxi.exe`, "sessions"},
		{`C:\Users\me\AppData\Local\Programs\Hoxi\Hoxi.exe`, "-p", "fix bug"},
	} {
		if !ShouldHandle(args, noEnv) {
			t.Fatalf("expected explicit CLI invocation %v to enter CLI mode", args)
		}
	}

	// `hoxi serve` rewrites to `--no-desktop`
	rewritten, ok := IsServeCommand([]string{"hoxi", "serve", "--address", "127.0.0.1:5410"})
	if !ok {
		t.Fatal("expected IsServeCommand to match `hoxi serve`")
	}
	if ShouldHandle(rewritten, noEnv) {
		t.Fatalf("expected rewritten serve args %v to run headless server, not CLI", rewritten)
	}
}

func TestNormalizeRuntime(t *testing.T) {
	cases := map[string]string{
		"":           "native",
		"native":     "native",
		"hoxi":       "native",
		"oc":         "opencode",
		"opencode":   "opencode",
		"claude":     "claude-code",
		"claudecode": "claude-code",
		"agy":        "antigravity",
		"gemini":     "antigravity",
		"gemini-cli": "gemini-cli",
		"geminicli":  "gemini-cli",
		"qoder":      "qoder",
		"codebuddy":  "codebuddy",
		"cb":         "codebuddy",
	}
	for in, want := range cases {
		if got := NormalizeRuntime(in); got != want {
			t.Fatalf("NormalizeRuntime(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestInstallSymlink(t *testing.T) {
	tmpDir := t.TempDir()
	fakeExe := filepath.Join(tmpDir, "Hoxi")
	if err := os.WriteFile(fakeExe, []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(tmpDir, "bin")
	linkPath, err := InstallSymlink(fakeExe, binDir)
	if err != nil {
		t.Fatalf("InstallSymlink failed: %v", err)
	}
	if linkPath != filepath.Join(binDir, "hoxi") {
		t.Fatalf("unexpected linkPath: %s", linkPath)
	}
	target, err := os.Readlink(linkPath)
	if err != nil {
		t.Fatalf("Readlink failed: %v", err)
	}
	if !strings.HasSuffix(target, "Hoxi") {
		t.Fatalf("unexpected symlink target: %s", target)
	}

	// Protecting a real standalone binary at <binDir>/hoxi from self-symlink overwrite.
	realDir := filepath.Join(tmpDir, "real-bin")
	if err := os.MkdirAll(realDir, 0755); err != nil {
		t.Fatal(err)
	}
	realExe := filepath.Join(realDir, "hoxi")
	if err := os.WriteFile(realExe, []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if got, err := InstallSymlink(realExe, realDir); err != nil || got != realExe {
		t.Fatalf("InstallSymlink(same file) = %q, %v; want %q, nil", got, err, realExe)
	}
	if fi, err := os.Lstat(realExe); err != nil || fi.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("expected %s to remain a regular file, mode=%v err=%v", realExe, fi.Mode(), err)
	}
	if _, err := InstallSymlink(fakeExe, realDir); err == nil {
		t.Fatalf("expected InstallSymlink to refuse overwriting existing regular file %s", realExe)
	}
}

func TestCLISingleTurnAndREPLWithGateway(t *testing.T) {
	var (
		focusedDesktop atomic.Bool
		repliedPerm    atomic.Value
		activeRuntime  atomic.Value
		lastPrompt     atomic.Value
	)
	activeRuntime.Store("native")

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	})
	mux.HandleFunc("/api/hoxi/sessions", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode([]runner.SessionInfo{
				{ID: "ses_test_1", Runtime: activeRuntime.Load().(string), SandboxMode: "local", Directory: "/tmp/proj", Title: "Test Session"},
			})
			return
		}
		var body struct {
			Runtime string `json:"runtime"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Runtime != "" {
			activeRuntime.Store(body.Runtime)
		}
		_ = json.NewEncoder(w).Encode(runner.SessionInfo{
			ID:          "ses_test_1",
			Runtime:     activeRuntime.Load().(string),
			SandboxMode: "local",
			Directory:   "/tmp/proj",
			Title:       "Test Session",
		})
	})
	mux.HandleFunc("/api/hoxi/sessions/ses_test_1/runtime", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Runtime string `json:"runtime"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		activeRuntime.Store(body.Runtime)
		_ = json.NewEncoder(w).Encode(runner.SessionInfo{
			ID:          "ses_test_1",
			Runtime:     body.Runtime,
			SandboxMode: "local",
			Directory:   "/tmp/proj",
			Title:       "Test Session",
		})
	})
	mux.HandleFunc("/api/hoxi/sessions/ses_test_1/prompt", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Text string `json:"text"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		lastPrompt.Store(body.Text)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	})
	mux.HandleFunc("/api/hoxi/permission/per_rnr_123/reply", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Reply string `json:"reply"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		repliedPerm.Store(body.Reply)
		_ = json.NewEncoder(w).Encode(true)
	})
	mux.HandleFunc("/api/hoxi/desktop/focus", func(w http.ResponseWriter, _ *http.Request) {
		focusedDesktop.Store(true)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	})
	mux.HandleFunc("/api/hoxi/event", func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("directory"); got != "/tmp/proj" {
			http.Error(w, "missing directory query", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		events := []runner.SSEEvent{
			{Type: "server.heartbeat", Properties: map[string]any{}},
			{Type: "session.status", Properties: map[string]any{"sessionID": "ses_other", "status": map[string]any{"type": "idle"}}},
			{Type: "session.status", Properties: map[string]any{"sessionID": "ses_test_1", "status": map[string]any{"type": "busy"}}},
			{Type: "message.part.delta", Properties: map[string]any{"sessionID": "ses_other", "messageID": "msg_other", "partID": "prt_other", "field": "text", "delta": "WRONG SESSION"}},
			{Type: "message.part.delta", Properties: map[string]any{"sessionID": "ses_test_1", "messageID": "msg_a_1", "partID": "prt_r_1", "field": "text", "delta": "Analyzing codebase..."}},
			{Type: "message.part.updated", Properties: map[string]any{"part": runner.MessagePart{
				ID: "prt_t_1", SessionID: "ses_test_1", MessageID: "msg_a_1", Type: "tool", Tool: "bash",
				State: &runner.ToolState{Status: "completed", Title: "go test ./...", Time: &runner.PartTime{Start: 100, End: 250}},
			}}},
			{Type: "permission.asked", Properties: map[string]any{
				"id":         "per_rnr_123",
				"sessionID":  "ses_test_1",
				"permission": "bash",
				"metadata":   map[string]any{"command": "rm -rf dist"},
			}},
			{Type: "message.part.delta", Properties: map[string]any{"sessionID": "ses_test_1", "messageID": "msg_a_1", "partID": "prt_txt_1", "field": "text", "delta": "All tests passed!"}},
			{Type: "session.status", Properties: map[string]any{"sessionID": "ses_test_1", "status": map[string]any{"type": "idle"}}},
		}
		for _, evt := range events {
			raw, _ := json.Marshal(evt)
			fmt.Fprintf(w, "data: %s\n\n", string(raw))
			if flusher != nil {
				flusher.Flush()
			}
		}
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	// 1. Test one-shot `hoxi run` with permission approval
	var outBuf, errBuf bytes.Buffer
	code := Run(
		context.Background(),
		[]string{"hoxi", "run", "--address", addr, "run tests and clean dist"},
		strings.NewReader("y\n"),
		&outBuf,
		&errBuf,
		addr,
		nil,
	)
	if code != 0 {
		t.Fatalf("expected exit code 0, got %d (stderr: %s)", code, errBuf.String())
	}
	output := outBuf.String()
	for _, want := range []string{"Analyzing codebase...", "go test ./...", "Approval Required", "All tests passed!"} {
		if !strings.Contains(output, want) {
			t.Fatalf("expected output to contain %q, got:\n%s", want, output)
		}
	}
	if got, _ := repliedPerm.Load().(string); got != "once" {
		t.Fatalf("expected permission reply 'once', got %q", got)
	}

	// 1b. Fail-closed regression: empty input or EOF on stdin must reject permission, never auto-approve.
	for _, emptyStdin := range []string{"\n", ""} {
		repliedPerm.Store("")
		outBuf.Reset()
		errBuf.Reset()
		if c := Run(
			context.Background(),
			[]string{"hoxi", "run", "--address", addr, "run tests and clean dist"},
			strings.NewReader(emptyStdin),
			&outBuf,
			&errBuf,
			addr,
			nil,
		); c != 0 {
			t.Fatalf("expected exit code 0 on empty stdin %q, got %d (stderr: %s)", emptyStdin, c, errBuf.String())
		}
		if got, _ := repliedPerm.Load().(string); got != "reject" {
			t.Fatalf("expected fail-closed 'reject' on stdin %q, got %q", emptyStdin, got)
		}
	}

	// 2. Test interactive REPL slash commands (/runtime claude, custom /估值 forwarding, unknown rejection, /sessions, /open, /exit)
	cmdWsDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(cmdWsDir, ".opencode", "commands"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cmdWsDir, ".opencode", "commands", "估值.md"), []byte("---\ndescription: Valuation\n---\nAnalyze $ARGUMENTS"), 0o644); err != nil {
		t.Fatal(err)
	}
	outBuf.Reset()
	errBuf.Reset()
	replInput := strings.Join([]string{
		"/runtime claude",
		"/估值 腾讯控股",
		"y",
		"/unknown_repl_cmd",
		"/sessions",
		"/open",
		"/exit",
	}, "\n") + "\n"
	code = Run(
		context.Background(),
		[]string{"hoxi", "--address", addr, "--dir", cmdWsDir},
		strings.NewReader(replInput),
		&outBuf,
		&errBuf,
		addr,
		nil,
	)
	if code != 0 {
		t.Fatalf("expected REPL exit code 0, got %d (stderr: %s)", code, errBuf.String())
	}
	if got := lastPrompt.Load().(string); got != "/估值 腾讯控股" {
		t.Fatalf("expected REPL to forward custom command '/估值 腾讯控股', got %q", got)
	}
	if !strings.Contains(errBuf.String(), `Unknown command "/unknown_repl_cmd"`) {
		t.Fatalf("expected unknown slash command error in stderr, got %q", errBuf.String())
	}
	if got := activeRuntime.Load().(string); got != "claude-code" {
		t.Fatalf("expected runtime to switch to claude-code, got %q", got)
	}
	if !focusedDesktop.Load() {
		t.Fatal("expected /open to trigger /api/hoxi/desktop/focus")
	}

	for _, tc := range []struct {
		name    string
		args    []string
		prompt  string
		runtime string
	}{
		{"quoted prompt", []string{"browser --help"}, "browser --help", "native"},
		{"unquoted prompt", []string{"explain", "browser", "usage"}, "explain browser usage", "native"},
		{"literal after delimiter", []string{"--", "browser", "--help"}, "browser --help", "native"},
		{"unicode literal after delimiter", []string{"--", "browser", "—help"}, "browser —help", "native"},
		{"explicit prompt value", []string{"--prompt", "--help"}, "--help", "native"},
		{"option after prompt", []string{"explain browser", "--runtime", "claude"}, "explain browser", "claude-code"},
		{"explicit opencode runtime", []string{"explain browser", "-r", "opencode"}, "explain browser", "opencode"},
		{"option value resembling help", []string{"explain browser", "--model", "--help"}, "explain browser", "native"},
		{"run literal after delimiter", []string{"run", "--", "browser", "--help"}, "browser --help", "native"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outBuf.Reset()
			errBuf.Reset()
			lastPrompt.Store("")
			code := Run(context.Background(), append([]string{"hoxi"}, tc.args...),
				strings.NewReader("y\n"), &outBuf, &errBuf, addr, nil)
			if code != 0 {
				t.Fatalf("exit=%d, stderr=%s", code, errBuf.String())
			}
			if got := lastPrompt.Load(); got != tc.prompt {
				t.Errorf("sent prompt=%q, want %q", got, tc.prompt)
			}
			if got := activeRuntime.Load(); got != tc.runtime {
				t.Errorf("runtime=%q, want %q", got, tc.runtime)
			}
		})
	}
}

func TestStreamTurnUnifiedSSEFilterHeartbeatAndResync(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/hoxi/sessions/ses_target/prompt", func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("directory"); got != "/tmp/wt" {
			http.Error(w, "missing directory", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	})
	mux.HandleFunc("/api/hoxi/sessions/ses_target/message", func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("directory"); got != "/tmp/wt" {
			http.Error(w, "missing directory", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode([]runner.MessageTurn{
			{
				Info: runner.MessageInfo{ID: "msg_old_u", SessionID: "ses_target", Role: "user"},
				Parts: []runner.MessagePart{
					{ID: "prt_old_u", SessionID: "ses_target", MessageID: "msg_old_u", Type: "text", Text: "prior prompt"},
				},
			},
			{
				Info: runner.MessageInfo{ID: "msg_old_a", SessionID: "ses_target", Role: "assistant"},
				Parts: []runner.MessagePart{
					{ID: "prt_old_a", SessionID: "ses_target", MessageID: "msg_old_a", Type: "text", Text: "prior answer"},
				},
			},
			{
				Info: runner.MessageInfo{ID: "msg_u_2", SessionID: "ses_target", Role: "user"},
				Parts: []runner.MessagePart{
					{ID: "prt_u_2", SessionID: "ses_target", MessageID: "msg_u_2", Type: "text", Text: "current prompt"},
				},
			},
			{
				Info: runner.MessageInfo{ID: "msg_a_2", SessionID: "ses_target", Role: "assistant"},
				Parts: []runner.MessagePart{
					{ID: "prt_txt_2", SessionID: "ses_target", MessageID: "msg_a_2", Type: "text", Text: "Hello recovered world!"},
				},
			},
		})
	})
	mux.HandleFunc("/api/hoxi/permission", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"id": "per_other", "sessionID": "ses_other", "permission": "bash"},
		})
	})
	mux.HandleFunc("/api/hoxi/sessions/status", func(w http.ResponseWriter, _ *http.Request) {
		// Turn already settled to idle during the gap before resync.
		_ = json.NewEncoder(w).Encode(map[string]runner.SessionStatus{})
	})
	mux.HandleFunc("/api/hoxi/event", func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("directory"); got != "/tmp/wt" {
			http.Error(w, "missing directory", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		frames := []any{
			runner.SSEEvent{Type: "server.heartbeat", Properties: map[string]any{}},
			// Other session events across different property shapes must be ignored.
			runner.SSEEvent{Type: "message.updated", Properties: map[string]any{
				"info": runner.MessageInfo{ID: "msg_other", SessionID: "ses_other", Role: "assistant"},
			}},
			runner.SSEEvent{Type: "message.part.updated", Properties: map[string]any{
				"part": runner.MessagePart{ID: "prt_other", SessionID: "ses_other", MessageID: "msg_other", Type: "text", Text: "noise"},
			}},
			runner.SSEEvent{Type: "session.updated", Properties: map[string]any{
				"info": runner.SessionInfo{ID: "ses_other", Title: "Other"},
			}},
			runner.SSEEvent{Type: "session.error", Properties: map[string]any{
				"sessionID": "ses_other",
				"error":     map[string]any{"name": "OtherSessionFailed"},
			}},
			// Wrapped /global/event frame for target session.
			map[string]any{
				"directory": "/tmp/wt",
				"payload": runner.SSEEvent{
					Type:       "message.part.delta",
					Properties: map[string]any{"sessionID": "ses_target", "messageID": "msg_a_2", "partID": "prt_txt_2", "field": "text", "delta": "Hello "},
				},
			},
			// Stream resync recovers "recovered world!" from /message and sees idle from /sessions/status.
			runner.SSEEvent{Type: "hoxi.stream.resync", Properties: map[string]any{}},
		}
		for _, frame := range frames {
			raw, _ := json.Marshal(frame)
			fmt.Fprintf(w, "data: %s\n\n", string(raw))
			if flusher != nil {
				flusher.Flush()
			}
		}
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	client := NewClient(srv.URL, true)
	session := &runner.SessionInfo{
		ID:        "ses_target",
		Runtime:   "opencode",
		Directory: "/tmp/wt",
	}
	var outBuf, errBuf bytes.Buffer
	renderer := NewTurnRenderer(nil, &outBuf, &errBuf, client, session.Directory)
	var seenTypes []string
	err := client.StreamTurn(context.Background(), session, "current prompt", "build", "m1", "p1", func(evt runner.SSEEvent) {
		seenTypes = append(seenTypes, evt.Type)
		if sid := sseEventSessionID(evt); sid != "ses_target" {
			t.Errorf("unexpected event sessionID %q in %+v", sid, evt)
		}
		renderer.HandleEvent(context.Background(), evt)
	})
	renderer.Finish()
	if err != nil {
		t.Fatalf("StreamTurn failed: %v", err)
	}
	for _, typ := range seenTypes {
		if typ == "server.heartbeat" || typ == "hoxi.stream.resync" {
			t.Fatalf("control event %q should not be forwarded to onEvent", typ)
		}
	}
	gotOut := strings.TrimSpace(outBuf.String())
	if gotOut != "Hello recovered world!" {
		t.Fatalf("rendered output = %q, want %q", gotOut, "Hello recovered world!")
	}
}

func TestCLICodeIndexSubcommand(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc RunServer() {\n\tprintln(\"ok\")\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".hoxi"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".hoxi", "cloudflared.json"), []byte(`{"token":"secret"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	var outBuf, errBuf bytes.Buffer
	code := runCodeIndexCommand([]string{"search", "--dir", dir, "RunServer"}, dir, &outBuf, &errBuf)
	if code != 0 || !strings.Contains(outBuf.String(), "RunServer") {
		t.Fatalf("code-index search failed (code=%d): out=%s err=%s", code, outBuf.String(), errBuf.String())
	}

	outBuf.Reset()
	errBuf.Reset()
	code = runCodeIndexCommand([]string{"inspect", "--dir", dir, "--path", "main.go", "--symbol", "RunServer"}, dir, &outBuf, &errBuf)
	if code != 0 || !strings.Contains(outBuf.String(), "func RunServer()") {
		t.Fatalf("code-index inspect failed (code=%d): out=%s err=%s", code, outBuf.String(), errBuf.String())
	}

	outBuf.Reset()
	errBuf.Reset()
	code = runCodeIndexCommand([]string{"context", "--dir", dir, "--symbol", "RunServer"}, dir, &outBuf, &errBuf)
	if code != 0 || !strings.Contains(outBuf.String(), "func RunServer()") {
		t.Fatalf("code-index context failed (code=%d): out=%s err=%s", code, outBuf.String(), errBuf.String())
	}

	outBuf.Reset()
	errBuf.Reset()
	code = runCodeIndexCommand([]string{"map", "--dir", dir, "--limit", "5"}, dir, &outBuf, &errBuf)
	if code != 0 || !strings.Contains(outBuf.String(), "main.go") || !strings.Contains(outBuf.String(), "RunServer") {
		t.Fatalf("code-index map failed (code=%d): out=%s err=%s", code, outBuf.String(), errBuf.String())
	}

	outBuf.Reset()
	errBuf.Reset()
	code = runCodeIndexCommand([]string{"map", "--dir", dir, "--path", ".hoxi"}, dir, &outBuf, &errBuf)
	if code == 0 {
		t.Fatalf("expected code-index map on protected .hoxi directory to fail, got out=%s", outBuf.String())
	}

	outBuf.Reset()
	errBuf.Reset()
	code = runCodeIndexCommand([]string{"inspect", "--dir", dir, "--path", ".hoxi/cloudflared.json"}, dir, &outBuf, &errBuf)
	if code == 0 {
		t.Fatalf("expected code-index inspect on .hoxi/cloudflared.json to fail, got out=%s", outBuf.String())
	}
}

func TestDocCommandStandaloneReadAndProtectedPaths(t *testing.T) {
	dir := t.TempDir()
	var outBuf, errBuf bytes.Buffer
	attDir := filepath.Join(dir, ".hoxi", "attachments")
	if err := os.MkdirAll(attDir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(attDir, "report.csv")
	if err := os.WriteFile(file, []byte("月份,收入,成本\n11月,158000,52000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"inspect", "read", "extract"} {
		outBuf.Reset()
		want := "| 11月 | 158000 | 52000 |"
		if action == "inspect" {
			want = `"columns": 3`
		}
		if code := runDocCommand([]string{action, file, "--format", "md"}, dir, nil, &outBuf, &errBuf); code != 0 || !strings.Contains(outBuf.String(), want) {
			t.Fatalf("%s: code=%d out=%s err=%s", action, code, &outBuf, &errBuf)
		}
	}

	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("API_KEY=secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".hoxi", "cloudflared.json"), []byte(`{"token":"sec"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{".env", ".hoxi/cloudflared.json", ".git/config", "hoxi.json"} {
		outBuf.Reset()
		errBuf.Reset()
		if c := runDocCommand([]string{"read", forbidden, "--dir", dir}, dir, nil, &outBuf, &errBuf); c == 0 || !strings.Contains(errBuf.String(), "forbidden") {
			t.Fatalf("expected hoxi doc read %q to fail, got code=0 out=%s", forbidden, outBuf.String())
		}
	}
}

func TestDocCommandNoWritersOrOverrides(t *testing.T) {
	RegisterSubcommand("doc", "replacement", func(context.Context, SubcommandContext) int { return 0 })
	if isRegisteredSubcommand("doc") {
		t.Fatal("doc dispatcher can be replaced")
	}
	for _, name := range []string{"inspect", " READ ", "extract", "help"} {
		RegisterDocAction(name, "replacement", func(*flag.FlagSet) DocAction { return nil })
	}
	var help, stderr bytes.Buffer
	if runDocCommand([]string{"--help"}, "", nil, &help, &stderr) != 0 || !strings.Contains(help.String(), "doc inspect") || strings.Contains(help.String(), "replacement") {
		t.Fatalf("unexpected standalone help: %s, %s", &help, &stderr)
	}
	dir := t.TempDir()
	for _, name := range []string{"write-docx", "write-pptx", "write-pdf", "write-xlsx", "set-cell", "edit-xlsx"} {
		var out, errOut bytes.Buffer
		src := strings.NewReader("document")
		code := Run(t.Context(), []string{"hoxi", "doc", name, filepath.Join(dir, "output"), "--from", "-"}, src, &out, &errOut, "", nil)
		if strings.Contains(help.String(), name) || code != 2 || !strings.Contains(errOut.String(), "Unknown doc action") || out.Len() != 0 || src.Len() != len("document") {
			t.Fatalf("%s: code=%d out=%s err=%s help=%s", name, code, &out, &errOut, &help)
		}
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatalf("unexpected document output: %v, %v", files, err)
	}
}

func TestShouldHandleSkipsDesktopAppLaunchFlags(t *testing.T) {
	for _, args := range [][]string{
		{"Hoxi.exe", "--app", "cutark"},
		{"Hoxi.exe", "--app=cutark", "--app-tab=studio"},
		{"/Applications/Hoxi.app/Contents/MacOS/Hoxi", "-app", "cutark"},
	} {
		if ShouldHandle(args, nil) {
			t.Fatalf("expected ShouldHandle(%v) == false for desktop app launch", args)
		}
	}
}

func TestStreamTurnAbortsSessionOnContextCancelAndSlashLSP(t *testing.T) {
	var abortCalls atomic.Int32
	promptSent := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/hoxi/event":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if fl, ok := w.(http.Flusher); ok {
				_, _ = fmt.Fprint(w, "data: {\"type\":\"server.heartbeat\"}\n\n")
				fl.Flush()
			}
			<-r.Context().Done()
		case r.Method == http.MethodPost && r.URL.Path == "/api/hoxi/sessions/ses_cancel_1/prompt":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
			select {
			case <-promptSent:
			default:
				close(promptSent)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/api/hoxi/sessions/ses_cancel_1/abort":
			abortCalls.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/hoxi/lsp":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"id":"gopls","name":"Go (gopls LSP)","root":"/tmp/repo","status":"connected","active":true,"openDocuments":2}]`))
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	client := NewClient(srv.URL, true)
	sess := &runner.SessionInfo{
		ID:        "ses_cancel_1",
		Directory: "/tmp/repo",
		Runtime:   string(runner.RuntimeNative),
		ModelID:   "claude-sonnet-4-6",
	}

	turnCtx, cancel := context.WithCancel(context.Background())
	go func() {
		<-promptSent
		cancel()
	}()
	_ = client.StreamTurn(turnCtx, sess, "long task", "build", "claude-sonnet-4-6", "anthropic", nil)
	if abortCalls.Load() != 1 {
		t.Fatalf("expected cancelled StreamTurn to call /abort once, got %d", abortCalls.Load())
	}

	// Verify /lsp slash command renders active LSP status cleanly.
	var out, errOut bytes.Buffer
	opts := Options{Directory: "/tmp/repo", Runtime: string(runner.RuntimeNative)}
	done := handleSlashCommand(context.Background(), "/lsp", client, &opts, &sess, func() (*runner.SessionInfo, error) {
		return sess, nil
	}, func(string) {}, &out, &errOut)
	if done || errOut.Len() > 0 || !strings.Contains(out.String(), "Go (gopls LSP)") || !strings.Contains(out.String(), "active (2 open)") {
		t.Fatalf("unexpected /lsp output: done=%v out=%q err=%q", done, out.String(), errOut.String())
	}
}
