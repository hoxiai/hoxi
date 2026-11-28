package handoff

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHandoffSourceAliasNormalization(t *testing.T) {
	cases := map[string]ExternalToolID{
		"":                   "",
		"all":                "",
		"ALL":                "",
		"claude":             ExternalToolClaude,
		"claude-code":        ExternalToolClaude,
		"claudecode":         ExternalToolClaude,
		"codex":              ExternalToolCodex,
		"codex-cli":          ExternalToolCodex,
		"gemini":             ExternalToolGemini,
		"agy":                ExternalToolGemini,
		"antigravity":        ExternalToolGemini,
		"gemini-antigravity": ExternalToolGemini,
		"opencode":           ExternalToolOpenCode,
		"oc":                 ExternalToolOpenCode,
		"opencode-cli":       ExternalToolOpenCode,
		"grok":               ExternalToolGrok,
		"grok-cli":           ExternalToolGrok,
		"cb":                 ExternalToolCodeBuddy,
		"codebuddy":          ExternalToolCodeBuddy,
		"qoder":              ExternalToolQoder,
		"trae":               ExternalToolTrae,
	}
	for raw, want := range cases {
		if got := NormalizeExternalSource(raw); got != want {
			t.Fatalf("NormalizeExternalSource(%q) = %q, want %q", raw, got, want)
		}
	}

	workspaceDir := t.TempDir()
	setupSyntheticCLIHome(t, workspaceDir)
	svc := NewService(0, "testpass", workspaceDir, nil)
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	for alias, wantSource := range map[string]ExternalToolID{
		"claude":   ExternalToolClaude,
		"codex":    ExternalToolCodex,
		"gemini":   ExternalToolGemini,
		"agy":      ExternalToolGemini,
		"opencode": ExternalToolOpenCode,
		"oc":       ExternalToolOpenCode,
		"grok":     ExternalToolGrok,
		"cb":       ExternalToolCodeBuddy,
		"qoder":    ExternalToolQoder,
		"trae":     ExternalToolTrae,
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/hoxi/handoff/sessions?source="+alias, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET sessions?source=%s HTTP %d: %s", alias, rec.Code, rec.Body.String())
		}
		var resp HandoffSessionsResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal sessions?source=%s: %v", alias, err)
		}
		if len(resp.Sessions) != 1 || resp.Sessions[0].Source != wantSource {
			t.Fatalf("source=%q returned %+v, want 1 session from %s", alias, resp.Sessions, wantSource)
		}
	}

	// Preview also accepts short alias and rejects unknown source cleanly.
	recPrev := httptest.NewRecorder()
	mux.ServeHTTP(recPrev, httptest.NewRequest(http.MethodGet, "/api/hoxi/handoff/preview?source=claude&id=claude-sess-1", nil))
	if recPrev.Code != http.StatusOK {
		t.Fatalf("preview with alias claude failed: %d %s", recPrev.Code, recPrev.Body.String())
	}

	recBad := httptest.NewRecorder()
	mux.ServeHTTP(recBad, httptest.NewRequest(http.MethodGet, "/api/hoxi/handoff/preview?source=unknown-tool&id=grok-sess-1", nil))
	if recBad.Code != http.StatusNotFound || !strings.Contains(recBad.Body.String(), "unsupported external source") {
		t.Fatalf("expected unsupported source error, got %d %s", recBad.Code, recBad.Body.String())
	}

	// Import accepts short alias and rejects unknown source cleanly.
	body, _ := json.Marshal(HandoffImportRequest{Source: "unknown-tool", SessionID: "grok-sess-1"})
	recImpBad := httptest.NewRecorder()
	mux.ServeHTTP(recImpBad, httptest.NewRequest(http.MethodPost, "/api/hoxi/handoff/import", bytes.NewReader(body)))
	var impResp HandoffImportResponse
	_ = json.Unmarshal(recImpBad.Body.Bytes(), &impResp)
	if impResp.OK || !strings.Contains(impResp.Error, "unsupported external source") {
		t.Fatalf("expected import unsupported source error, got %+v", impResp)
	}
}

func TestWriteEightDimHandoffMemoryErrorsAndFixes(t *testing.T) {
	readSection5 := func(t *testing.T, detail *ExternalSessionDetail) string {
		t.Helper()
		memPath := filepath.Join(t.TempDir(), "ses_mem.md")
		if err := writeEightDimHandoffMemory(memPath, "ses_mem", "/tmp/proj", detail); err != nil {
			t.Fatalf("writeEightDimHandoffMemory: %v", err)
		}
		raw, err := os.ReadFile(memPath)
		if err != nil {
			t.Fatalf("read memory: %v", err)
		}
		text := string(raw)
		if strings.Contains(text, "Preserved in imported tool call outputs") {
			t.Fatalf("hardcoded placeholder must be removed, got:\n%s", text)
		}
		start := strings.Index(text, "## 5. Errors & Fixes\n")
		end := strings.Index(text, "\n## 6. Todo")
		if start < 0 || end <= start {
			t.Fatalf("missing section 5 boundaries in:\n%s", text)
		}
		return strings.TrimSpace(text[start+len("## 5. Errors & Fixes\n") : end])
	}

	// 1. Clean fallback when no errors occurred (including normal read mentioning "error" and exit code 0)
	noErrSec := readSection5(t, &ExternalSessionDetail{
		Summary: ExternalSessionSummary{ID: "s1", SourceLabel: "Claude Code", Title: "Clean run"},
		Turns: []NormalizedTurn{
			{Role: "user", Text: "Inspect errors.go"},
			{
				Role: "assistant",
				Tools: []NormalizedToolCall{
					{Tool: "read", Input: map[string]interface{}{"file_path": "errors.go"}, Output: "package errs\n// error helper\nfunc New() error { return nil }", Status: "completed"},
					{Tool: "bash", Input: map[string]interface{}{"command": "go test ./..."}, Output: "ok  pkg/errs\nexit status 0", Status: "completed"},
				},
			},
		},
	})
	if noErrSec != "- No tool errors recorded in imported turns." {
		t.Fatalf("unexpected no-error section 5:\n%s", noErrSec)
	}

	// 2. Explicit error + edit + rerun resolution, implicit bash failure + resolution, and unresolved trailing error
	mixedSec := readSection5(t, &ExternalSessionDetail{
		Summary: ExternalSessionSummary{ID: "s2", SourceLabel: "Codex CLI", Title: "Fix build"},
		Turns: []NormalizedTurn{
			{Role: "user", Text: "Run tests and fix failures"},
			{
				Role: "assistant",
				Tools: []NormalizedToolCall{
					{
						Tool:   "bash",
						Input:  map[string]interface{}{"command": "go test ./internal/auth"},
						Output: "go test ./internal/auth\n--- FAIL: TestVerifyToken (0.01s)\n    verify_test.go:19: expired token accepted\nFAIL\tgithub.com/hoxiai/hoxi/internal/auth\t0.1s\nexit status 1",
						Status: "completed", // implicit failure from parser
					},
					{
						Tool:   "edit",
						Input:  map[string]interface{}{"file_path": "internal/auth/verify.go"},
						Output: "<tool_use_error>oldString not found in file</tool_use_error>",
						Status: "error",
					},
					{
						Tool:   "edit",
						Input:  map[string]interface{}{"file_path": "internal/auth/verify.go"},
						Output: "Updated internal/auth/verify.go",
						Status: "completed",
					},
					{
						Tool:   "bash",
						Input:  map[string]interface{}{"command": "go test ./internal/auth"},
						Output: "ok\tgithub.com/hoxiai/hoxi/internal/auth\t0.1s",
						Status: "completed",
					},
				},
			},
			{
				Role: "assistant",
				Tools: []NormalizedToolCall{
					{
						Tool:   "bash",
						Input:  map[string]interface{}{"command": "go vet ./internal/gateway"},
						Output: "internal/gateway/server.go:42: unreachable code",
						Status: "failed",
					},
				},
			},
		},
	})
	for _, want := range []string{
		"`bash` (`go test ./internal/auth`)",
		"FAIL: TestVerifyToken",
		"Fix: edited `internal/auth/verify.go`, then `bash` (`go test ./internal/auth`) succeeded",
		"`edit` (`internal/auth/verify.go`)",
		"oldString not found in file",
		"Fix: `edit` (`internal/auth/verify.go`) succeeded",
		"`bash` (`go vet ./internal/gateway`)",
		"unreachable code",
		"Status: unresolved",
	} {
		if !strings.Contains(mixedSec, want) {
			t.Fatalf("expected section 5 to contain %q, got:\n%s", want, mixedSec)
		}
	}

	// 3. Deduplication & strict bounding (12 distinct errors with very long multiline outputs)
	var manyTools []NormalizedToolCall
	// Repeated identical error twice before succeeding -> deduplicated to 1 resolved entry
	manyTools = append(manyTools,
		NormalizedToolCall{Tool: "bash", Input: map[string]interface{}{"command": "cmd-0"}, Output: "Error: transient failure 0", Status: "error"},
		NormalizedToolCall{Tool: "bash", Input: map[string]interface{}{"command": "cmd-0"}, Output: "Error: transient failure 0", Status: "error"},
		NormalizedToolCall{Tool: "bash", Input: map[string]interface{}{"command": "cmd-0"}, Output: "ok", Status: "completed"},
	)
	longTail := strings.Repeat("x", 300)
	for i := 1; i <= 11; i++ {
		manyTools = append(manyTools, NormalizedToolCall{
			Tool:   "bash",
			Input:  map[string]interface{}{"command": fmt.Sprintf("cmd-%d", i)},
			Output: fmt.Sprintf("line1\nError: failure %d %s\nline3", i, longTail),
			Status: "error",
		})
	}
	boundedSec := readSection5(t, &ExternalSessionDetail{
		Summary: ExternalSessionSummary{ID: "s3", SourceLabel: "OpenCode CLI", Title: "Many errors"},
		Turns:   []NormalizedTurn{{Role: "assistant", Tools: manyTools}},
	})
	lines := strings.Split(boundedSec, "\n")
	// 1 omitted notice + 8 most recent entries = 9 lines max
	if len(lines) != maxHandoffErrorEntries+1 {
		t.Fatalf("expected %d lines (omitted + %d recent), got %d:\n%s", maxHandoffErrorEntries+1, maxHandoffErrorEntries, len(lines), boundedSec)
	}
	if !strings.Contains(lines[0], "4 earlier tool error(s) omitted") {
		t.Fatalf("expected 4 earlier errors omitted (12 distinct - 8 kept), got %q", lines[0])
	}
	for _, line := range lines {
		if len(line) > 350 {
			t.Fatalf("expected bounded single-line entry, got len=%d: %s", len(line), line)
		}
	}
	if !strings.Contains(boundedSec, "cmd-11") || strings.Contains(boundedSec, "`cmd-0`") {
		t.Fatalf("expected most recent errors kept and oldest omitted, got:\n%s", boundedSec)
	}
}
