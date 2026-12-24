package lsp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func mockManagerWithConfiner(t *testing.T, confiner ProcessConfiner) (*Manager, string) {
	t.Helper()
	t.Setenv("HOXI_TEST_MOCK_LSP", "1")
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "mock.proj"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var opts []ManagerOption
	if confiner != nil {
		opts = append(opts, WithConfiner(confiner))
	}
	mgr := NewManager(opts...)
	mgr.specs = []serverSpec{{
		ID:          "mock",
		DisplayName: "Mock",
		LanguageIDs: map[string]string{".mock": "mock"},
		Markers:     []string{"mock.proj"},
		Candidates:  []commandCandidate{{Bin: exe, Args: []string{"-test.run=^$"}}},
	}}
	t.Cleanup(mgr.Close)
	return mgr, ws
}

func TestStalledLSPStdinWriteCancelsAndReapsProcess(t *testing.T) {
	var cleaned atomic.Int32
	mgr, ws := mockManagerWithConfiner(t, func(_ context.Context, spec LaunchSpec) (ConfinedLaunch, error) {
		return ConfinedLaunch{
			BinaryPath: spec.BinaryPath,
			Args:       spec.Args,
			Env:        spec.BaseEnv,
			Cleanup:    func() { cleaned.Add(1) },
		}, nil
	})

	srcPath := filepath.Join(ws, "stall.mock")
	if err := os.WriteFile(srcPath, []byte("STALL_STDIN\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx := WithSessionScope(context.Background(), "ses_stall_1")
	report, handled := mgr.DiagnoseFile(ctx, ws, srcPath)
	if !handled || !strings.Contains(report, "Passed: mock LSP") {
		t.Fatalf("expected initial diagnose to succeed before stall, got handled=%v report=%q", handled, report)
	}

	// Grab the live client so we can assert transport & writer teardown directly.
	mgr.mu.Lock()
	var client *lspClient
	for _, c := range mgr.clients {
		client = c
	}
	mgr.mu.Unlock()
	if client == nil {
		t.Fatal("expected active mock LSP client")
	}

	// Fill the OS stdin pipe buffer with large payloads while the mock server
	// is stuck in `select {}` and no longer reading os.Stdin.
	bigText := strings.Repeat("0123456789abcdef", 8*1024) // 128 KiB per write
	var writeErr error
	started := time.Now()
	for i := 0; i < 32; i++ {
		wCtx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		writeErr = client.notify(wCtx, "textDocument/didChange", map[string]any{
			"textDocument":   map[string]any{"uri": PathToURI(srcPath), "version": i + 2},
			"contentChanges": []map[string]any{{"text": bigText}},
		})
		cancel()
		if writeErr != nil {
			break
		}
	}
	if !errors.Is(writeErr, context.DeadlineExceeded) {
		t.Fatalf("expected stalled stdin write to fail with DeadlineExceeded, got %v", writeErr)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("stalled write took too long to cancel: %v", elapsed)
	}

	// Writer goroutine, reader goroutine, process, and cleanup hook must all finish promptly.
	select {
	case <-client.writerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("writeLoop goroutine did not exit after cancelled stalled write")
	}
	select {
	case <-client.closed:
	case <-time.After(2 * time.Second):
		t.Fatal("readLoop/process did not exit after cancelled stalled write")
	}
	deadline := time.Now().Add(2 * time.Second)
	for cleaned.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if cleaned.Load() != 1 {
		t.Fatalf("expected cleanup hook to run exactly once, got %d", cleaned.Load())
	}
}

func TestSessionScopedConfinementIsolationAndForgetSession(t *testing.T) {
	var (
		mu             sync.Mutex
		launchedBySess = map[string]int{}
		cleanedBySess  = map[string]int{}
	)
	mgr, ws := mockManagerWithConfiner(t, func(_ context.Context, spec LaunchSpec) (ConfinedLaunch, error) {
		mu.Lock()
		launchedBySess[spec.SessionID]++
		mu.Unlock()
		sid := spec.SessionID
		return ConfinedLaunch{
			BinaryPath: spec.BinaryPath,
			Args:       spec.Args,
			Env:        spec.BaseEnv,
			Cleanup: func() {
				mu.Lock()
				cleanedBySess[sid]++
				mu.Unlock()
			},
		}, nil
	})

	srcPath := filepath.Join(ws, "app.mock")
	if err := os.WriteFile(srcPath, []byte("func Compute(x int) int { return x }\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Missing session scope MUST fail closed when a confiner is configured.
	if _, _, err := mgr.Hover(context.Background(), ws, srcPath, 1, 1, "Compute"); err == nil || !strings.Contains(err.Error(), "session scope") {
		t.Fatalf("expected unscoped hover to fail closed, got err=%v", err)
	}

	// 2. Two sessions in the same local workspace get isolated LSP instances.
	ctxA := WithSessionScope(context.Background(), "ses_alpha")
	ctxB := WithSessionScope(context.Background(), "ses_beta")

	if txt, srv, err := mgr.Hover(ctxA, ws, srcPath, 1, 1, "Compute"); err != nil || srv != "mock" || !strings.Contains(txt, "Compute") {
		t.Fatalf("ses_alpha hover failed: txt=%q srv=%q err=%v", txt, srv, err)
	}
	if txt, srv, err := mgr.Hover(ctxB, ws, srcPath, 1, 1, "Compute"); err != nil || srv != "mock" || !strings.Contains(txt, "Compute") {
		t.Fatalf("ses_beta hover failed: txt=%q srv=%q err=%v", txt, srv, err)
	}

	mu.Lock()
	if launchedBySess["ses_alpha"] != 1 || launchedBySess["ses_beta"] != 1 {
		t.Fatalf("expected separate LSP launches per session, got %+v", launchedBySess)
	}
	mu.Unlock()

	// 3. ForgetSession("ses_alpha") tears down only ses_alpha and cleans up its resources.
	mgr.ForgetSession("ses_alpha")
	mu.Lock()
	cleanA := cleanedBySess["ses_alpha"]
	cleanB := cleanedBySess["ses_beta"]
	mu.Unlock()
	if cleanA != 1 || cleanB != 0 {
		t.Fatalf("expected only ses_alpha cleaned up (a=%d b=%d)", cleanA, cleanB)
	}

	// ses_beta remains alive without restarting.
	if _, srv, err := mgr.Hover(ctxB, ws, srcPath, 1, 1, "Compute"); err != nil || srv != "mock" {
		t.Fatalf("expected ses_beta LSP to remain healthy after ForgetSession(ses_alpha): srv=%q err=%v", srv, err)
	}
	mu.Lock()
	if launchedBySess["ses_beta"] != 1 {
		t.Fatalf("expected ses_beta to reuse its existing LSP instance, launches=%d", launchedBySess["ses_beta"])
	}
	mu.Unlock()
}

func TestConfinerErrorFailsClosedWithoutLaunchingProcess(t *testing.T) {
	mgr, ws := mockManagerWithConfiner(t, func(_ context.Context, _ LaunchSpec) (ConfinedLaunch, error) {
		return ConfinedLaunch{}, errors.New("sandbox unavailable")
	})
	srcPath := filepath.Join(ws, "app.mock")
	if err := os.WriteFile(srcPath, []byte("func Compute() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx := WithSessionScope(context.Background(), "ses_denied")
	if _, _, err := mgr.Hover(ctx, ws, srcPath, 1, 1, "Compute"); err == nil || !strings.Contains(err.Error(), "sandbox unavailable") {
		t.Fatalf("expected confiner error to fail closed, got %v", err)
	}
	if report, handled := mgr.DiagnoseFile(ctx, ws, srcPath); handled || report != "" {
		t.Fatalf("expected DiagnoseFile to fall back cleanly when confiner refuses launch, got handled=%v report=%q", handled, report)
	}
}

func TestSanitizeLSPEnvStripsSecretsAndExecHijackVars(t *testing.T) {
	in := []string{
		"PATH=/usr/local/bin:/usr/bin",
		"GOPATH=/Users/dev/go",
		"OPENAI_API_KEY=sk-proj-1234567890123456789012345",
		"ANTHROPIC_API_KEY=sk-ant-1234567890123456789012345",
		"GITHUB_TOKEN=ghp_123456789012345678901234567890",
		"MY_SERVICE_SECRET=verysecret",
		"CUSTOM_VAL=sk-1234567890123456789012345",
		"PROXY_CRED=https://alice:hunter2@proxy.internal:8080",
		"SSH_AUTH_SOCK=/tmp/ssh.sock",
		"LD_PRELOAD=/tmp/evil.so",
		"DYLD_INSERT_LIBRARIES=/tmp/evil.dylib",
		"PYTHONSTARTUP=/tmp/evil.py",
		"GIT_ASKPASS=/tmp/askpass",
	}
	out := sanitizeLSPEnvList(in)
	got := make(map[string]string, len(out))
	for _, kv := range out {
		k, v, ok := strings.Cut(kv, "=")
		if ok {
			got[k] = v
		}
	}
	for _, keep := range []string{"PATH", "GOPATH", "GIT_TERMINAL_PROMPT", "GCM_INTERACTIVE", "GOTELEMETRY", "PYTHONDONTWRITEBYTECODE"} {
		if _, ok := got[keep]; !ok {
			t.Fatalf("expected safe env var %q to be preserved, got %+v", keep, got)
		}
	}
	for _, drop := range []string{
		"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "GITHUB_TOKEN", "MY_SERVICE_SECRET",
		"CUSTOM_VAL", "PROXY_CRED", "SSH_AUTH_SOCK", "LD_PRELOAD",
		"DYLD_INSERT_LIBRARIES", "PYTHONSTARTUP", "GIT_ASKPASS",
	} {
		if _, ok := got[drop]; ok {
			t.Fatalf("expected sensitive/hijack env var %q to be stripped", drop)
		}
	}
}

func TestWorkspaceSymbolsRanksExactMatchesAndFiltersSecretsAndOutsidePaths(t *testing.T) {
	var starts atomic.Int32
	mgr, ws := mockManagerWithConfiner(t, func(_ context.Context, spec LaunchSpec) (ConfinedLaunch, error) {
		starts.Add(1)
		return ConfinedLaunch{
			BinaryPath: spec.BinaryPath,
			Args:       spec.Args,
			Env:        spec.BaseEnv,
		}, nil
	})
	srcPath := filepath.Join(ws, "app.mock")
	if err := os.WriteFile(srcPath, []byte("func Compute(x int) int { return x }\nfunc ComputeHelper() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Missing session scope fails closed.
	if _, err := mgr.WorkspaceSymbols(context.Background(), ws, "Compute", 10); err == nil {
		t.Fatal("expected unscoped WorkspaceSymbols to fail closed")
	}

	ctx := WithSessionScope(context.Background(), "ses_ws_sym")
	if _, err := mgr.ActiveWorkspaceSymbols(context.Background(), ws, "Compute", 10); err == nil {
		t.Fatal("warm-only enrichment requires session scope too")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := mgr.WorkspaceSymbols(canceled, ws, "Compute", 10); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled query to stop before launch, got %v", err)
	}
	if got, err := mgr.ActiveWorkspaceSymbols(ctx, ws, "Compute", 10); err != nil || len(got) != 0 || starts.Load() != 0 {
		t.Fatalf("enrichment cold-started a server: starts=%d matches=%v err=%v", starts.Load(), got, err)
	}

	// Explicit workspace/symbol still starts the detected language server.
	matches, err := mgr.WorkspaceSymbols(ctx, ws, "Compute", 10)
	if err != nil {
		t.Fatalf("WorkspaceSymbols failed: %v", err)
	}
	if len(matches) != 2 {
		t.Fatalf("expected 2 filtered in-workspace matches (excluding .env and outside), got %d: %+v", len(matches), matches)
	}
	if matches[0].Name != "Compute" || matches[0].Kind != "function" || matches[0].Location.RelPath != "app.mock" {
		t.Fatalf("expected exact match Compute ranked first, got %+v", matches[0])
	}
	if matches[1].Name != "ComputeHelper" {
		t.Fatalf("expected ComputeHelper second, got %+v", matches[1])
	}
	if got, err := mgr.ActiveWorkspaceSymbols(ctx, ws, "Compute", 1); err != nil || len(got) != 1 || got[0].Name != "Compute" {
		t.Fatalf("warm search failed: %v, %v", got, err)
	}
	other := WithSessionScope(ctx, "ses_other")
	if got, err := mgr.ActiveWorkspaceSymbols(other, ws, "Compute", 10); err != nil || len(got) != 0 || starts.Load() != 1 {
		t.Fatalf("another session must not borrow or start a server: %v, %v, starts=%d", got, err, starts.Load())
	}

	// LSP 3.17 WorkspaceSymbol without location.range resolves the real declaration line and preview.
	raw317 := []byte(`[{"name":"ComputeHelper","kind":12,"location":{"uri":"` + PathToURI(srcPath) + `"}}]`)
	parsed317 := parseWorkspaceSymbols(raw317, ws, "mock")
	if len(parsed317) != 1 || parsed317[0].Location.Range.Start.Line != 1 || !strings.Contains(parsed317[0].Location.Preview, "ComputeHelper") {
		t.Fatalf("expected rangeless LSP 3.17 WorkspaceSymbol to resolve line 1 and preview, got %+v", parsed317)
	}
}
