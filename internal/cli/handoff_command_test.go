package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/hoxiai/hoxi/internal/handoff"
	"github.com/hoxiai/hoxi/internal/runner"
)

func TestHandoffCommandAliasesSubcommandsAndTargetRuntime(t *testing.T) {
	var (
		mu             sync.Mutex
		lastListSource string
		importCount    int
		lastImportReq  handoff.HandoffImportRequest
		switchedRT     string
		switchedSID    string
	)

	reset := func() {
		mu.Lock()
		lastListSource = ""
		importCount = 0
		lastImportReq = handoff.HandoffImportRequest{}
		switchedRT = ""
		switchedSID = ""
		mu.Unlock()
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	})
	mux.HandleFunc("/api/hoxi/handoff/sessions", func(w http.ResponseWriter, r *http.Request) {
		src := r.URL.Query().Get("source")
		mu.Lock()
		lastListSource = src
		mu.Unlock()
		sessions := []handoff.ExternalSessionSummary{
			{ID: "claude-1", Source: handoff.ExternalToolClaude, Title: "Fix auth", CWD: "/tmp/proj", TurnCount: 4, MatchesCWD: true},
			{ID: "codex-1", Source: handoff.ExternalToolCodex, Title: "Add tests", CWD: "/tmp/proj", TurnCount: 3, MatchesCWD: true},
			{ID: "gemini-1", Source: handoff.ExternalToolGemini, Title: "Refactor UI", CWD: "/tmp/proj", TurnCount: 2, MatchesCWD: true},
			{ID: "oc-1", Source: handoff.ExternalToolOpenCode, Title: "Bench", CWD: "/tmp/proj", TurnCount: 5, MatchesCWD: true},
			{ID: "grok-1", Source: handoff.ExternalToolGrok, Title: "Debug", CWD: "/tmp/proj", TurnCount: 2, MatchesCWD: true},
		}
		var out []handoff.ExternalSessionSummary
		for _, s := range sessions {
			if src == "" || string(s.Source) == src {
				out = append(out, s)
			}
		}
		_ = json.NewEncoder(w).Encode(handoff.HandoffSessionsResponse{Sessions: out})
	})
	mux.HandleFunc("/api/hoxi/handoff/import", func(w http.ResponseWriter, r *http.Request) {
		var req handoff.HandoffImportRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		importCount++
		lastImportReq = req
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(handoff.HandoffImportResponse{
			OK:            true,
			ImportedTurns: 4,
			Session: map[string]interface{}{
				"id":      "ses_nat_imp_1",
				"runtime": "native",
				"title":   "Imported",
			},
		})
	})
	mux.HandleFunc("/api/hoxi/runner/claude-code/models", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"default": "claude-sonnet-4-6",
			"models":  []map[string]any{{"id": "claude-sonnet-4-6", "name": "Claude Sonnet 4.6"}},
		})
	})
	mux.HandleFunc("/api/hoxi/sessions/ses_nat_imp_1/runtime", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Runtime string `json:"runtime"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		switchedSID = "ses_nat_imp_1"
		switchedRT = body.Runtime
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(runner.SessionInfo{
			ID: "ses_nat_imp_1", Runtime: body.Runtime, Directory: "/tmp/proj", Title: "Imported",
		})
	})
	mux.HandleFunc("/api/hoxi/sessions/ses_nat_imp_1", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(runner.SessionInfo{
			ID: "ses_nat_imp_1", Runtime: "native", Directory: "/tmp/proj", Title: "Imported",
		})
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	// 1. Short --from aliases normalize cleanly in `hoxi handoff list`
	for alias, want := range map[string]string{
		"claude":   "claude-code",
		"codex":    "codex-cli",
		"gemini":   "gemini-antigravity",
		"agy":      "gemini-antigravity",
		"opencode": "opencode-cli",
		"oc":       "opencode-cli",
		"grok":     "grok-cli",
	} {
		reset()
		var outBuf, errBuf bytes.Buffer
		code := runHandoffCommand(context.Background(), []string{"list", "--from", alias}, "/tmp/proj", addr, nil, &outBuf, &errBuf)
		if code != 0 {
			t.Fatalf("handoff list --from %s failed (code=%d): %s", alias, code, errBuf.String())
		}
		mu.Lock()
		gotSrc, gotImports := lastListSource, importCount
		mu.Unlock()
		if gotSrc != want {
			t.Fatalf("handoff list --from %s sent source=%q, want %q", alias, gotSrc, want)
		}
		if gotImports != 0 {
			t.Fatalf("handoff list must never import, got %d imports", gotImports)
		}
	}

	// 2. Unknown subcommands and invalid list args must fail cleanly with exit 2 and never import
	for _, badArgs := range [][]string{
		{"status"},
		{"foobar", "--from", "claude"},
		{"list", "claude-1"},
		{"list", "--id", "claude-1"},
		{"list", "--from", "unknown-cli"},
		{"import", "--to", "not-a-runtime"},
	} {
		reset()
		var outBuf, errBuf bytes.Buffer
		code := runHandoffCommand(context.Background(), badArgs, "/tmp/proj", addr, nil, &outBuf, &errBuf)
		if code != 2 {
			t.Fatalf("runHandoffCommand(%v) = %d, want 2 (out=%q err=%q)", badArgs, code, outBuf.String(), errBuf.String())
		}
		mu.Lock()
		gotImports := importCount
		mu.Unlock()
		if gotImports != 0 {
			t.Fatalf("runHandoffCommand(%v) must not import, got %d imports", badArgs, gotImports)
		}
	}

	// 3. Default import must NOT pass runtime name ("native") into PreferredProviderID
	reset()
	var outBuf, errBuf bytes.Buffer
	code := runHandoffCommand(context.Background(), []string{"import", "--from", "claude", "claude-1"}, "/tmp/proj", addr, nil, &outBuf, &errBuf)
	if code != 0 {
		t.Fatalf("handoff import failed (code=%d): %s", code, errBuf.String())
	}
	mu.Lock()
	gotReq, gotSwitched := lastImportReq, switchedRT
	mu.Unlock()
	if gotReq.PreferredProviderID != "" {
		t.Fatalf("expected empty PreferredProviderID on default import, got %q", gotReq.PreferredProviderID)
	}
	if gotReq.Source != handoff.ExternalToolClaude || gotReq.SessionID != "claude-1" {
		t.Fatalf("unexpected import req: %+v", gotReq)
	}
	if gotSwitched != "" {
		t.Fatalf("expected no runtime switch for default native import, got %q", gotSwitched)
	}

	// 4. Explicit --to claude must NOT pollute PreferredProviderID and must switch runtime cleanly
	reset()
	outBuf.Reset()
	errBuf.Reset()
	code = runHandoffCommand(context.Background(), []string{"import", "--from", "codex", "--to", "claude"}, "/tmp/proj", addr, nil, &outBuf, &errBuf)
	if code != 0 {
		t.Fatalf("handoff import --to claude failed (code=%d): %s", code, errBuf.String())
	}
	mu.Lock()
	gotReq, gotSID, gotSwitched := lastImportReq, switchedSID, switchedRT
	mu.Unlock()
	if gotReq.PreferredProviderID != "" {
		t.Fatalf("expected empty PreferredProviderID with --to claude, got %q", gotReq.PreferredProviderID)
	}
	if gotSID != "ses_nat_imp_1" || gotSwitched != "claude-code" {
		t.Fatalf("expected SwitchRuntime to claude-code for ses_nat_imp_1, got sid=%q rt=%q", gotSID, gotSwitched)
	}
	if !strings.Contains(outBuf.String(), "(runtime: claude-code)") {
		t.Fatalf("expected output to report target runtime, got: %s", outBuf.String())
	}

	// 5. REPL `/handoff claude` normalizes alias too
	reset()
	outBuf.Reset()
	errBuf.Reset()
	code = Run(context.Background(), []string{"hoxi", "--address", addr, "--dir", "/tmp/proj"}, strings.NewReader("/handoff claude\n/exit\n"), &outBuf, &errBuf, addr, nil)
	if code != 0 {
		t.Fatalf("REPL /handoff claude failed (code=%d): %s", code, errBuf.String())
	}
	mu.Lock()
	gotSrc, gotReq := lastListSource, lastImportReq
	mu.Unlock()
	if gotSrc != "claude-code" || gotReq.Source != handoff.ExternalToolClaude {
		t.Fatalf("REPL /handoff claude got listSource=%q importSource=%q", gotSrc, gotReq.Source)
	}
}
