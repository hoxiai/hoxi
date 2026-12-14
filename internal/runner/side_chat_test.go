package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hoxiai/hoxi/internal/llm"
)

type stubSideChatLLM struct {
	target     llm.Target
	answer     string
	err        error
	lastPrompt string
	lastReq    llm.Request
	calls      int
}

func (f *stubSideChatLLM) Resolve(providerID, modelID, _, _ string) llm.Target {
	if providerID != "" && modelID != "" && f.target.HasEndpoint {
		return llm.Target{ProviderID: providerID, ModelID: modelID, HasEndpoint: true}
	}
	return f.target
}

func (f *stubSideChatLLM) Complete(_ context.Context, _ llm.Target, req llm.Request) (string, error) {
	f.calls++
	f.lastPrompt = req.Prompt
	f.lastReq = req
	if f.err != nil {
		return "", f.err
	}
	return f.answer, nil
}

func TestBuildSideChatSnapshotAdaptiveTiersAndRedaction(t *testing.T) {
	t.Parallel()
	var turns []MessageTurn
	for i := 1; i <= 10; i++ {
		turns = append(turns,
			MessageTurn{
				Info:  MessageInfo{ID: fmt.Sprintf("u%d", i), Role: "user"},
				Parts: []MessagePart{{ID: fmt.Sprintf("pu%d", i), Type: "text", Text: fmt.Sprintf("Turn %d question about module %d", i, i)}},
			},
			MessageTurn{
				Info: MessageInfo{ID: fmt.Sprintf("a%d", i), Role: "assistant"},
				Parts: []MessagePart{
					{
						ID:   fmt.Sprintf("pt%d", i),
						Type: "tool",
						Tool: "bash",
						State: &ToolState{
							Status: "completed",
							Title:  fmt.Sprintf("run test %d", i),
							Input:  map[string]interface{}{"command": fmt.Sprintf("go test ./pkg%d", i)},
							Output: fmt.Sprintf("TOOL_OUT_%d ", i) + strings.Repeat("log_chunk ", 250) + " Authorization: Bearer sk-live-secret999999999999999",
						},
					},
					{
						ID:   fmt.Sprintf("pr%d", i),
						Type: "text",
						Text: fmt.Sprintf("Turn %d answer summary", i),
					},
				},
			},
		)
	}
	rec := SessionRecord{ID: "ses_side_snap", Turns: turns}

	// Tight budget forces tier degradation while keeping latest turn tool details.
	snap, meta := BuildSideChatSnapshot(rec, 6000)
	if meta.TotalTurns != 10 || meta.Tier < 2 {
		t.Fatalf("expected degraded tier >= 2 for tight budget, got %+v", meta)
	}
	if !strings.Contains(snap, "Turn 10 question") || !strings.Contains(snap, "TOOL_OUT_10") {
		t.Fatalf("expected latest turn preserved in rich detail, got:\n%s", snap)
	}
	if strings.Contains(snap, "sk-live-secret999999999999999") {
		t.Fatalf("expected secret redacted in side-chat snapshot")
	}
}

func TestHandleSessionSideChatWorksWhileMainSessionBusyAndNeverMutatesTurns(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	svc := NewService(root, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	stub := &stubSideChatLLM{
		target: llm.Target{ProviderID: "openai", ModelID: "gpt-4o-mini", HasEndpoint: true},
		answer: "Because caching would serve stale auth state.",
	}
	svc.SetLLM(stub)

	info := createSandboxSession(t, svc, string(RuntimeNative), root, "local")
	_, _, _ = svc.store.Update(info.ID, func(r *SessionRecord) {
		r.ProviderID = "openai"
		r.ModelID = "gpt-4o"
		r.Turns = []MessageTurn{
			{Info: MessageInfo{ID: "m1", Role: "user"}, Parts: []MessagePart{{ID: "p1", Type: "text", Text: "Refactor auth middleware"}}},
			{Info: MessageInfo{ID: "m2", Role: "assistant"}, Parts: []MessagePart{{ID: "p2", Type: "text", Text: "Updating middleware without response cache."}}},
		}
	})

	// Simulate an active, busy main turn holding turnMu + procs[id].
	unlock := svc.turnMu.lock(info.ID)
	defer unlock()
	svc.mu.Lock()
	svc.procs[info.ID] = &activeProcess{}
	svc.mu.Unlock()
	defer func() {
		svc.mu.Lock()
		delete(svc.procs, info.ID)
		svc.mu.Unlock()
	}()

	body := `{"question":"Why skip caching here?","quote":"without response cache","history":[{"question":"Earlier q","answer":"Earlier a"}]}`
	w := httptest.NewRecorder()
	svc.handleSessionSubroutes(w, httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/"+info.ID+"/side-chat?directory="+root, strings.NewReader(body)))
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 even while main session busy, got %d: %s", w.Code, w.Body.String())
	}

	var resp SideChatResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Answer != stub.answer || resp.ProviderID != "openai" || resp.ModelID != "gpt-4o" {
		t.Fatalf("unexpected side-chat response: %+v", resp)
	}
	if resp.Snapshot.TurnsIncluded != 1 || resp.Snapshot.TotalTurns != 1 {
		t.Fatalf("unexpected snapshot meta: %+v", resp.Snapshot)
	}
	if !strings.Contains(stub.lastPrompt, "currently running in parallel") || !strings.Contains(stub.lastPrompt, "without response cache") {
		t.Fatalf("expected busy guard and quote in prompt:\n%s", stub.lastPrompt)
	}
	if stub.lastReq.ReasoningEffort != "low" {
		t.Fatalf("expected low reasoning effort for side chat, got %q", stub.lastReq.ReasoningEffort)
	}

	// Main session transcript must remain completely untouched.
	after, _ := svc.store.Get(info.ID)
	if len(after.Turns) != 2 {
		t.Fatalf("side chat mutated main session turns: got %d, want 2", len(after.Turns))
	}
}

func TestHandleSessionSideChatGuards(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	svc := NewService(root, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	info := createSandboxSession(t, svc, string(RuntimeNative), root, "local")

	// Empty question/quote -> 400.
	w := httptest.NewRecorder()
	svc.handleSessionSubroutes(w, httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/"+info.ID+"/side-chat", strings.NewReader(`{"question":"   "}`)))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty question, got %d", w.Code)
	}

	// Directory mismatch -> 409.
	wDir := httptest.NewRecorder()
	svc.handleSessionSubroutes(wDir, httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/"+info.ID+"/side-chat?directory="+t.TempDir(), strings.NewReader(`{"question":"hi"}`)))
	if wDir.Code != http.StatusConflict {
		t.Fatalf("expected 409 for mismatched directory, got %d", wDir.Code)
	}

	// Missing LLM client -> 503.
	wNoLLM := httptest.NewRecorder()
	svc.handleSessionSubroutes(wNoLLM, httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/"+info.ID+"/side-chat?directory="+root, strings.NewReader(`{"question":"hi"}`)))
	if wNoLLM.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when LLM client not set, got %d", wNoLLM.Code)
	}

	// CLI/non-HTTP session must NOT silently fall back to an unselected default HTTP provider.
	_, _, _ = svc.store.Update(info.ID, func(r *SessionRecord) {
		r.ProviderID = "claude-code"
		r.ModelID = "claude-opus"
	})
	svc.SetLLM(&stubSideChatFallbackLLM{
		defaultTarget: llm.Target{ProviderID: "default-prov", ModelID: "default-model", HasEndpoint: true},
		answer:        "unexpected fallback",
	})
	wNoModel := httptest.NewRecorder()
	svc.handleSessionSubroutes(wNoModel, httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/"+info.ID+"/side-chat?directory="+root, strings.NewReader(`{"question":"hi"}`)))
	if wNoModel.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 instead of silent fallback when session model is not HTTP-ready, got %d: %s", wNoModel.Code, wNoModel.Body.String())
	}
}

type stubSideChatFallbackLLM struct {
	defaultTarget llm.Target
	answer        string
}

func (f *stubSideChatFallbackLLM) Resolve(providerID, modelID, _, _ string) llm.Target {
	if providerID == "" && modelID == "" {
		return f.defaultTarget
	}
	return llm.Target{ProviderID: providerID, ModelID: modelID, HasEndpoint: false}
}

func (f *stubSideChatFallbackLLM) Complete(_ context.Context, _ llm.Target, _ llm.Request) (string, error) {
	return f.answer, nil
}
