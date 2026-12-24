package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/hoxiai/hoxi-agent/agent"
	"github.com/hoxiai/hoxi/internal/llm"
	"github.com/hoxiai/hoxi/internal/lsp"
	"github.com/hoxiai/hoxi/internal/runner"
	"github.com/hoxiai/hoxi/internal/sandbox"
)

type captureSchemaStreamClient struct {
	lastBody []byte
}

func (c *captureSchemaStreamClient) ResolveStreamTarget(providerID, modelID string) llm.StreamTarget {
	return llm.StreamTarget{
		ProviderID:   providerID,
		ModelID:      modelID,
		BaseURL:      "https://api.anthropic.com/v1",
		Protocol:     llm.ProtocolAnthropic,
		ContextLimit: 200_000,
		OutputLimit:  8_192,
		HasEndpoint:  true,
	}
}

func (c *captureSchemaStreamClient) OpenStream(_ context.Context, req llm.StreamHTTPRequest) (*http.Response, error) {
	c.lastBody = append([]byte(nil), req.Body...)
	sse := strings.Join([]string{
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"OK"}}`,
		`event: message_delta`,
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`,
		`event: message_stop`,
		`data: {"type":"message_stop"}`,
	}, "\n") + "\n\n"
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(sse))}, nil
}

func (c *captureSchemaStreamClient) ReportStreamOutcome(string, string, int64, error) {}

func TestNativeGatewayCodeIndexSchemaReflectsLSPAvailability(t *testing.T) {
	ws := t.TempDir()
	checkHasHover := func(lspEnabled bool) bool {
		t.Helper()
		stream := &captureSchemaStreamClient{}
		na := newGatewayNativeAgent(stream, nil, nil, nil, nil, nil)
		na.lspEnabled = func() bool { return lspEnabled }
		err := na.RunTurn(context.Background(), runner.NativeTurnRequest{
			SessionID:   "ses_gw_lsp_schema",
			WorktreeDir: ws,
			Mode:        "build",
			ProviderID:  "anthropic",
			ModelID:     "claude-sonnet-4-6",
			UserPrompt:  "Check code index schema",
		})
		if err != nil {
			t.Fatalf("RunTurn(lspEnabled=%v) failed: %v", lspEnabled, err)
		}
		var payload map[string]any
		if err := json.Unmarshal(stream.lastBody, &payload); err != nil {
			t.Fatalf("unmarshal payload: %v", err)
		}
		tools, _ := payload["tools"].([]any)
		for _, raw := range tools {
			tm, _ := raw.(map[string]any)
			if tm["name"] != "hoxi_code_index" {
				continue
			}
			schema, _ := tm["input_schema"].(map[string]any)
			props, _ := schema["properties"].(map[string]any)
			actions, _ := props["action"].(map[string]any)["enum"].([]any)
			for _, a := range actions {
				if a == "hover" {
					return true
				}
			}
			return false
		}
		t.Fatal("hoxi_code_index tool missing from gateway payload")
		return false
	}

	if checkHasHover(false) {
		t.Fatal("expected hoxi_code_index to omit LSP actions when gateway lspMgr is disabled")
	}
	if !checkHasHover(true) {
		t.Fatal("expected hoxi_code_index to include LSP actions when gateway lspMgr is enabled")
	}
}

func withTestLSPSandboxHooks(
	t *testing.T,
	canApply func() bool,
	wrapExec func(sandbox.Profile, string, []string) (string, []string, error),
) {
	t.Helper()
	lspSandboxMu.Lock()
	prevCan := lspSandboxCanApply
	prevWrap := lspSandboxWrapExec
	lspSandboxCanApply = canApply
	if wrapExec != nil {
		lspSandboxWrapExec = wrapExec
	}
	lspSandboxMu.Unlock()
	t.Cleanup(func() {
		lspSandboxMu.Lock()
		lspSandboxCanApply = prevCan
		lspSandboxWrapExec = prevWrap
		lspSandboxMu.Unlock()
	})
}

func TestNativeHostFailsClosedWhenLSPSandboxUnavailable(t *testing.T) {
	withTestLSPSandboxHooks(t, func() bool { return false }, nil)
	ws := t.TempDir()
	g := New(0, "pw", ws, nil, nil)
	t.Cleanup(g.CloseBrowser)
	if g.getLSPManager() != nil {
		t.Fatal("native host must not launch persistent language servers when OS sandbox is unavailable")
	}
	_, err := g.invokeNativeLSPToolAction(context.Background(), agent.ToolContext{SessionID: "ses_1", WorktreeDir: ws}, "hover", "main.go", "", 1, 1, 0)
	if err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("expected persistent LSP to be disabled, got %v", err)
	}
}

func TestNativeHostEnablesSessionConfinedLSPWhenSandboxAvailable(t *testing.T) {
	ws := t.TempDir()
	otherDir := t.TempDir()
	lockedDir := filepath.Join(ws, "locked")
	if err := os.MkdirAll(lockedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, "pkg", "calc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.com/confinedlsp\n\ngo 1.22\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "pkg", "calc", "calc.go"), []byte("package calc\n\nfunc Add(a, b int) int { return a + b }\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var (
		wrapMu           sync.Mutex
		capturedProfiles []sandbox.Profile
	)
	withTestLSPSandboxHooks(
		t,
		func() bool { return true },
		func(profile sandbox.Profile, bin string, args []string) (string, []string, error) {
			wrapMu.Lock()
			capturedProfiles = append(capturedProfiles, profile)
			wrapMu.Unlock()
			return bin, args, nil
		},
	)

	g := New(0, "pw", ws, nil, nil)
	t.Cleanup(g.CloseBrowser)
	if g.getLSPManager() == nil {
		t.Fatal("expected native host to initialize persistent LSP manager when OS sandbox is available")
	}

	sess, _, err := g.runner.CreateConversation(context.Background(), runner.CreateSessionRequest{
		Directory:     ws,
		Runtime:       string(runner.RuntimeNative),
		SandboxMode:   "local",
		ReadOnlyPaths: []string{"locked"},
	}, ws)
	if err != nil {
		t.Fatalf("CreateConversation failed: %v", err)
	}

	// 1. Fail closed when sessionID is missing, unknown, or workspace/projectRoot escapes session scope.
	for _, tc := range []struct {
		name string
		spec lsp.LaunchSpec
	}{
		{"missing session", lsp.LaunchSpec{WorktreeDir: ws, ProjectRoot: ws, BinaryPath: "/bin/true"}},
		{"unknown session", lsp.LaunchSpec{SessionID: "ses_nonexistent", WorktreeDir: ws, ProjectRoot: ws, BinaryPath: "/bin/true"}},
		{"outside workspace", lsp.LaunchSpec{SessionID: sess.ID, WorktreeDir: otherDir, ProjectRoot: otherDir, BinaryPath: "/bin/true"}},
		{"escaping project root", lsp.LaunchSpec{SessionID: sess.ID, WorktreeDir: ws, ProjectRoot: otherDir, BinaryPath: "/bin/true"}},
	} {
		if _, err := g.confineLSPProcess(context.Background(), tc.spec); err == nil {
			t.Fatalf("expected confineLSPProcess(%s) to fail closed", tc.name)
		}
	}

	// 2. Valid session produces a NetworkDeny, read-only workspace, scratch-only writable profile with scrubbed env.
	confined, err := g.confineLSPProcess(context.Background(), lsp.LaunchSpec{
		SessionID:   sess.ID,
		ServerID:    "gopls",
		WorktreeDir: ws,
		ProjectRoot: ws,
		BinaryPath:  "/usr/bin/gopls",
		Args:        []string{"serve"},
		BaseEnv: []string{
			"PATH=/usr/local/bin:/usr/bin",
			"OPENAI_API_KEY=sk-proj-1234567890123456789012345",
			"GITHUB_TOKEN=ghp_123456789012345678901234567890",
			"SSH_AUTH_SOCK=/tmp/ssh.sock",
		},
	})
	if err != nil {
		t.Fatalf("confineLSPProcess failed: %v", err)
	}

	wrapMu.Lock()
	if len(capturedProfiles) != 1 {
		wrapMu.Unlock()
		t.Fatalf("expected 1 wrapped sandbox profile, got %d", len(capturedProfiles))
	}
	prof := capturedProfiles[0]
	wrapMu.Unlock()

	if prof.Network.Mode != sandbox.NetworkDeny {
		t.Fatalf("expected NetworkDeny for LSP sandbox profile, got %q", prof.Network.Mode)
	}
	scratchDir := prof.Filesystem.TemporaryDirectory
	if scratchDir == "" {
		t.Fatal("expected dedicated scratch directory in LSP sandbox profile")
	}
	if _, err := os.Stat(scratchDir); err != nil {
		t.Fatalf("expected scratch directory %q to exist before cleanup: %v", scratchDir, err)
	}
	if len(prof.Filesystem.AllowWrite) != 2 || prof.Filesystem.AllowWrite[0].Path != scratchDir {
		t.Fatalf("expected scratchDir-only AllowWrite (+ /dev), got %+v", prof.Filesystem.AllowWrite)
	}
	foundLockedDenyExec := false
	canonLocked := canonicalLSPCheckPath(lockedDir)
	for _, r := range prof.Filesystem.DenyExec {
		if r.Path == canonLocked {
			foundLockedDenyExec = true
			break
		}
	}
	if !foundLockedDenyExec {
		t.Fatalf("expected session ReadOnlyPath %q in LSP DenyExec, got %+v", canonLocked, prof.Filesystem.DenyExec)
	}

	envMap := make(map[string]string, len(confined.Env))
	for _, kv := range confined.Env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			envMap[k] = v
		}
	}
	for _, secret := range []string{"OPENAI_API_KEY", "GITHUB_TOKEN", "SSH_AUTH_SOCK"} {
		if _, leaked := envMap[secret]; leaked {
			t.Fatalf("expected secret env %q to be scrubbed from LSP process env", secret)
		}
	}
	if envMap["GOPROXY"] != "off" || envMap["GOTELEMETRY"] != "off" || envMap["PYTHONDONTWRITEBYTECODE"] != "1" {
		t.Fatalf("expected offline/cache-safe LSP env overrides, got %+v", envMap)
	}
	if !strings.HasPrefix(envMap["TMPDIR"], scratchDir) || !strings.HasPrefix(envMap["GOCACHE"], scratchDir) {
		t.Fatalf("expected TMPDIR/GOCACHE inside scratchDir %q, got TMPDIR=%q GOCACHE=%q", scratchDir, envMap["TMPDIR"], envMap["GOCACHE"])
	}

	confined.Cleanup()
	if _, err := os.Stat(scratchDir); !os.IsNotExist(err) {
		t.Fatalf("expected Cleanup() to remove scratch directory %q, stat err=%v", scratchDir, err)
	}

	// 3. Live gopls session-scoped hover + diagnostics through Gateway -> Runner when gopls is installed.
	if _, err := exec.LookPath("gopls"); err != nil {
		return
	}
	hoverRaw, _ := json.Marshal(map[string]any{
		"action":    "hover",
		"path":      "pkg/calc/calc.go",
		"startLine": 3,
		"symbol":    "Add",
	})
	hoverRes, err := g.invokeNativeCodeIndexTool(context.Background(), agent.ToolContext{
		SessionID:   sess.ID,
		WorktreeDir: ws,
	}, hoverRaw)
	if err != nil || !strings.Contains(hoverRes.Output, "[gopls LSP]") || !strings.Contains(hoverRes.Output, "Add") {
		t.Fatalf("expected session-scoped gopls hover to succeed, out=%q err=%v", hoverRes.Output, err)
	}

	// Unscoped tool invocation MUST fail closed when confined manager is active.
	if _, err := g.invokeNativeCodeIndexTool(context.Background(), agent.ToolContext{WorktreeDir: ws}, hoverRaw); err == nil {
		t.Fatal("expected unscoped hoxi_code_index hover to fail closed under confined LSP")
	}

	// Session diagnostics runs through session-scoped LSP hook automatically.
	diag := g.runner.RunNativeDiagnostics(context.Background(), sess.ID, ws, filepath.Join(ws, "pkg", "calc", "calc.go"))
	if !strings.Contains(diag, "Passed: gopls LSP") {
		t.Fatalf("expected session diagnostics to use confined gopls LSP, got %q", diag)
	}

	// Deleting/forgetting the session cleans up its LSP scratch directory.
	wrapMu.Lock()
	liveScratch := capturedProfiles[len(capturedProfiles)-1].Filesystem.TemporaryDirectory
	wrapMu.Unlock()
	g.getLSPManager().ForgetSession(sess.ID)
	if _, err := os.Stat(liveScratch); !os.IsNotExist(err) {
		t.Fatalf("expected ForgetSession to remove LSP scratch dir %q, stat err=%v", liveScratch, err)
	}
}

func TestNativeLSPHostActionsAndCodeIndexEnrichment(t *testing.T) {
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, "pkg", "calc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, "pkg", "use"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite := func(rel, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(ws, filepath.FromSlash(rel)), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("go.mod", "module example.com/gwlsp\n\ngo 1.22\n")
	mustWrite("pkg/calc/calc.go", "package calc\n\n// Multiply returns a * b.\nfunc Multiply(a, b int) int {\n\treturn a * b\n}\n")
	mustWrite("pkg/use/use.go", "package use\n\nimport \"example.com/gwlsp/pkg/calc\"\n\nfunc Run() int {\n\treturn calc.Multiply(3, 4)\n}\n")
	mustWrite(".env", "SECRET_KEY=topsecret\n")

	g := New(0, "pw", ws, nil, nil)
	defer g.CloseBrowser()
	g.originMu.Lock()
	g.lspMgr = lsp.NewManager()
	g.originMu.Unlock()

	tc := agent.ToolContext{WorktreeDir: ws}

	// 1. Security: LSP tool actions must block secret and traversal paths.
	for _, bad := range []string{".env", "../escape.go"} {
		raw, _ := json.Marshal(map[string]any{"action": "hover", "path": bad, "startLine": 1})
		if _, err := g.invokeNativeCodeIndexTool(context.Background(), tc, raw); err == nil {
			t.Fatalf("expected disallowed path %q to be blocked", bad)
		}
	}

	// 2. Status reflects workspace Go project accurately.
	statuses := g.lspStatusForDir(ws)
	if len(statuses) == 0 || statuses[0].ID != "gopls" {
		t.Fatalf("expected gopls entry in LSP status, got %+v", statuses)
	}

	if _, err := exec.LookPath("gopls"); err != nil {
		t.Skip("gopls not installed; skipping live gopls gateway enrichment checks")
	}

	// Plain search works without starting a session's compiler in the background.
	searchRaw, _ := json.Marshal(map[string]any{"action": "search", "query": "Multiply"})
	cold, err := g.invokeNativeCodeIndexTool(context.Background(), tc, searchRaw)
	if err != nil || !strings.Contains(cold.Output, "Multiply") || g.lspStatusForDir(ws)[0].Active {
		t.Fatalf("cold search must use the ordinary index only, got: out=%q err=%v", cold.Output, err)
	}

	// 3. Direct LSP hover & definition via hoxi_code_index
	hoverRaw, _ := json.Marshal(map[string]any{
		"action":    "hover",
		"path":      "pkg/calc/calc.go",
		"startLine": 4,
		"symbol":    "Multiply",
	})
	hoverRes, err := g.invokeNativeCodeIndexTool(context.Background(), tc, hoverRaw)
	if err != nil || !strings.Contains(hoverRes.Output, "[gopls LSP]") || !strings.Contains(hoverRes.Output, "Multiply") {
		t.Fatalf("unexpected hover result: out=%q err=%v", hoverRes.Output, err)
	}

	defRaw, _ := json.Marshal(map[string]any{
		"action":    "definition",
		"path":      "pkg/use/use.go",
		"startLine": 6,
		"symbol":    "Multiply",
	})
	defRes, err := g.invokeNativeCodeIndexTool(context.Background(), tc, defRaw)
	if err != nil || !strings.Contains(defRes.Output, "pkg/calc/calc.go:4:") {
		t.Fatalf("unexpected definition result: out=%q err=%v", defRes.Output, err)
	}

	// 4. Callers query automatically enriches with LSP verified cross-package references.
	callersRaw, _ := json.Marshal(map[string]any{
		"action": "callers",
		"path":   "pkg/calc/calc.go",
		"symbol": "Multiply",
	})
	callersRes, err := g.invokeNativeCodeIndexTool(context.Background(), tc, callersRaw)
	if err != nil || !strings.Contains(callersRes.Output, "LSP verified references (gopls") || !strings.Contains(callersRes.Output, "pkg/use/use.go:6:") {
		t.Fatalf("expected LSP-enriched callers output, got: out=%q err=%v", callersRes.Output, err)
	}

	// 4b. Workspace symbol search, path-less definition/hover, and search enrichment.
	symbolsRaw, _ := json.Marshal(map[string]any{
		"action": "symbols",
		"query":  "Multiply",
	})
	symbolsRes, err := g.invokeNativeCodeIndexTool(context.Background(), tc, symbolsRaw)
	if err != nil || !strings.Contains(symbolsRes.Output, `[LSP] symbols for "Multiply"`) || !strings.Contains(symbolsRes.Output, "pkg/calc/calc.go:4:") {
		t.Fatalf("expected workspace symbols output, got: out=%q err=%v", symbolsRes.Output, err)
	}

	pathlessHoverRaw, _ := json.Marshal(map[string]any{
		"action": "hover",
		"symbol": "Multiply",
	})
	pathlessHoverRes, err := g.invokeNativeCodeIndexTool(context.Background(), tc, pathlessHoverRaw)
	if err != nil || !strings.Contains(pathlessHoverRes.Output, "[gopls LSP]") || !strings.Contains(pathlessHoverRes.Output, "Multiply") {
		t.Fatalf("expected path-less hover output, got: out=%q err=%v", pathlessHoverRes.Output, err)
	}

	searchRes, err := g.invokeNativeCodeIndexTool(context.Background(), tc, searchRaw)
	if err != nil || !strings.Contains(searchRes.Output, "LSP workspace symbols (") || !strings.Contains(searchRes.Output, "pkg/calc/calc.go:4:") {
		t.Fatalf("expected LSP-enriched search output, got: out=%q err=%v", searchRes.Output, err)
	}

	// Scoped search under pkg/use must not attach out-of-scope pkg/calc LSP symbols.
	scopedSearchRaw, _ := json.Marshal(map[string]any{
		"action": "search",
		"query":  "Multiply",
		"path":   "pkg/use",
	})
	scopedSearchRes, err := g.invokeNativeCodeIndexTool(context.Background(), tc, scopedSearchRaw)
	if err != nil || strings.Contains(scopedSearchRes.Output, "LSP workspace symbols (") {
		t.Fatalf("expected scoped search under pkg/use to exclude pkg/calc LSP symbols, got: out=%q err=%v", scopedSearchRes.Output, err)
	}

	// 5. Runner diagnostics prefers gopls when a test wires in the hook.
	g.runner.SetLSPDiagnosticsFunc(g.getLSPManager().DiagnoseFile)
	t.Cleanup(func() { g.runner.SetLSPDiagnosticsFunc(nil) })
	diag := g.runner.RunNativeDiagnostics(context.Background(), "ses_lsp_diag", ws, filepath.Join(ws, "pkg", "calc", "calc.go"))
	if !strings.Contains(diag, "Passed: gopls LSP") {
		t.Fatalf("expected runner diagnostics to use gopls LSP, got: %q", diag)
	}
}

func TestNativeHostLiveOSConfinedGopls(t *testing.T) {
	if !sandbox.CanApply() {
		t.Skip("OS sandbox backend unavailable or blocked by outer sandbox")
	}
	if _, err := exec.LookPath("gopls"); err != nil {
		t.Skip("gopls not installed; skipping live OS-confined gopls test")
	}
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, "pkg", "mathx"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.com/liveseatbeltlsp\n\ngo 1.22\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(ws, "pkg", "mathx", "mathx.go")
	if err := os.WriteFile(src, []byte("package mathx\n\n// Double returns x * 2.\nfunc Double(x int) int {\n\treturn x * 2\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	g := New(0, "pw", ws, nil, nil)
	t.Cleanup(g.CloseBrowser)
	if g.getLSPManager() == nil {
		t.Fatal("expected Gateway.New to enable confined LSP automatically when OS sandbox is available")
	}
	sess, _, err := g.runner.CreateConversation(context.Background(), runner.CreateSessionRequest{
		Directory:   ws,
		Runtime:     string(runner.RuntimeNative),
		SandboxMode: "local",
	}, ws)
	if err != nil {
		t.Fatalf("CreateConversation failed: %v", err)
	}

	// Real gopls running inside real macOS Seatbelt / Linux bwrap LSPProfile.
	hoverRaw, _ := json.Marshal(map[string]any{
		"action":    "hover",
		"path":      "pkg/mathx/mathx.go",
		"startLine": 4,
		"symbol":    "Double",
	})
	hoverRes, err := g.invokeNativeCodeIndexTool(context.Background(), agent.ToolContext{
		SessionID:   sess.ID,
		WorktreeDir: ws,
	}, hoverRaw)
	if err != nil || !strings.Contains(hoverRes.Output, "[gopls LSP]") || !strings.Contains(hoverRes.Output, "Double") {
		t.Fatalf("expected live OS-confined gopls hover to succeed, out=%q err=%v", hoverRes.Output, err)
	}

	diag := g.runner.RunNativeDiagnostics(context.Background(), sess.ID, ws, src)
	if !strings.Contains(diag, "Passed: gopls LSP") {
		t.Fatalf("expected live OS-confined gopls diagnostics to pass, got %q", diag)
	}

	// Introduce a real compile error and confirm live OS-confined gopls catches it.
	if err := os.WriteFile(src, []byte("package mathx\n\nfunc Double(x int) int {\n\treturn undefinedSymbol\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	badDiag := g.runner.RunNativeDiagnostics(context.Background(), sess.ID, ws, src)
	if !strings.Contains(badDiag, "[gopls LSP]") || !strings.Contains(badDiag, "undefined") {
		t.Fatalf("expected live OS-confined gopls diagnostics to report undefined symbol, got %q", badDiag)
	}

	// Restore valid source and verify path-less workspace/symbol definition & hover.
	if err := os.WriteFile(src, []byte("package mathx\n\n// Double returns x * 2.\nfunc Double(x int) int {\n\treturn x * 2\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	g.notifyNativeLSPFilesEdited(sess.ID, ws, []string{src})

	symDefRaw, _ := json.Marshal(map[string]any{
		"action": "definition",
		"symbol": "Double",
	})
	symDefRes, err := g.invokeNativeCodeIndexTool(context.Background(), agent.ToolContext{
		SessionID:   sess.ID,
		WorktreeDir: ws,
	}, symDefRaw)
	if err != nil || !strings.Contains(symDefRes.Output, "pkg/mathx/mathx.go:4:") || !strings.Contains(symDefRes.Output, "Double") {
		t.Fatalf("expected path-less LSP definition via workspace/symbol to resolve Double, out=%q err=%v", symDefRes.Output, err)
	}

	symHoverRaw, _ := json.Marshal(map[string]any{
		"action": "hover",
		"symbol": "Double",
	})
	symHoverRes, err := g.invokeNativeCodeIndexTool(context.Background(), agent.ToolContext{
		SessionID:   sess.ID,
		WorktreeDir: ws,
	}, symHoverRaw)
	if err != nil || !strings.Contains(symHoverRes.Output, "[gopls LSP]") || !strings.Contains(symHoverRes.Output, "Double") {
		t.Fatalf("expected path-less LSP hover via workspace/symbol to succeed, out=%q err=%v", symHoverRes.Output, err)
	}
}
