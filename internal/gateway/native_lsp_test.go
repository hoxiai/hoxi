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
	"testing"

	"github.com/hoxiai/hoxi-agent/agent"
	"github.com/hoxiai/hoxi/internal/llm"
	"github.com/hoxiai/hoxi/internal/lsp"
	"github.com/hoxiai/hoxi/internal/runner"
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

func TestNativeHostDoesNotEnablePersistentLSP(t *testing.T) {
	ws := t.TempDir()
	g := New(0, "pw", ws, nil, nil)
	t.Cleanup(g.CloseBrowser)
	if g.getLSPManager() != nil {
		t.Fatal("native host must not launch persistent language servers")
	}
	_, err := g.invokeNativeLSPToolAction(context.Background(), agent.ToolContext{WorktreeDir: ws}, "hover", "main.go", "", 1, 1, 0)
	if err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("expected persistent LSP to be disabled, got %v", err)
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

	// 5. Runner diagnostics prefers gopls when a test wires in the hook.
	g.runner.SetLSPDiagnosticsFunc(g.getLSPManager().DiagnoseFile)
	t.Cleanup(func() { g.runner.SetLSPDiagnosticsFunc(nil) })
	diag := g.runner.RunNativeDiagnostics(context.Background(), "ses_lsp_diag", ws, filepath.Join(ws, "pkg", "calc", "calc.go"))
	if !strings.Contains(diag, "Passed: gopls LSP") {
		t.Fatalf("expected runner diagnostics to use gopls LSP, got: %q", diag)
	}
}
