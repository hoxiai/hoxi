package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/agyhook"
	"github.com/hoxiai/hoxi/internal/llm"
	"github.com/hoxiai/hoxi/internal/testutil/execstub"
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

	// Missing LLM client for non-CLI session -> 503.
	_, _, _ = svc.store.Update(info.ID, func(r *SessionRecord) {
		r.ProviderID = "openai"
		r.ModelID = "gpt-4o"
	})
	wNoLLM := httptest.NewRecorder()
	svc.handleSessionSubroutes(wNoLLM, httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/"+info.ID+"/side-chat?directory="+root, strings.NewReader(`{"question":"hi"}`)))
	if wNoLLM.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when LLM client not set, got %d", wNoLLM.Code)
	}

	// Unconfigured HTTP provider must NOT silently fall back to an unselected default HTTP provider.
	_, _, _ = svc.store.Update(info.ID, func(r *SessionRecord) {
		r.ProviderID = "unconfigured-http"
		r.ModelID = "some-model"
	})
	fallbackStub := &stubSideChatFallbackLLM{
		defaultTarget: llm.Target{ProviderID: "default-prov", ModelID: "default-model", HasEndpoint: true},
		answer:        "unexpected fallback",
	}
	svc.SetLLM(fallbackStub)
	wNoModel := httptest.NewRecorder()
	svc.handleSessionSubroutes(wNoModel, httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/"+info.ID+"/side-chat?directory="+root, strings.NewReader(`{"question":"hi"}`)))
	if wNoModel.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 instead of silent fallback when session model is not ready, got %d: %s", wNoModel.Code, wNoModel.Body.String())
	}

	// Missing local CLI binary must return 503 and NEVER fall back to an unselected HTTP provider.
	_, _, _ = svc.store.Update(info.ID, func(r *SessionRecord) {
		r.Runtime = string(RuntimeClaudeCode)
		r.ProviderID = string(RuntimeClaudeCode)
		r.ModelID = "claude-opus"
	})
	svc.sideChatBinResolver = func(cliRuntime, _ string) (string, bool, string) {
		return "", false, cliRuntime + " binary not installed"
	}
	wMissingCLI := httptest.NewRecorder()
	svc.handleSessionSubroutes(wMissingCLI, httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/"+info.ID+"/side-chat?directory="+root, strings.NewReader(`{"question":"hi"}`)))
	if wMissingCLI.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when local CLI binary is missing, got %d: %s", wMissingCLI.Code, wMissingCLI.Body.String())
	}
	if !strings.Contains(wMissingCLI.Body.String(), "binary not installed") {
		t.Fatalf("expected missing binary detail, got: %s", wMissingCLI.Body.String())
	}
}

func TestHandleSessionSideChatViaLocalCLIWhileBusyAndIsolated(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	svc := NewService(root, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	// Intentionally leave svc.llmClient == nil to prove local CLI side chat works
	// even when zero HTTP providers are configured.

	binDir := t.TempDir()
	cwdFile := filepath.Join(t.TempDir(), "cwd.txt")
	argsFile := filepath.Join(t.TempDir(), "args.txt")
	stdinFile := filepath.Join(t.TempDir(), "stdin.txt")
	codexStub := execstub.Write(t, binDir, "codex", fmt.Sprintf(`#!/bin/sh
pwd > %q
printf '%%s\n' "$@" > %q
cat > %q
printf '{"type":"thread.started","thread_id":"thr_ephemeral_side"}\n'
printf '{"type":"item.completed","item":{"id":"m1","type":"agent_message","text":"Codex read-only side answer."}}\n'
printf '{"type":"turn.completed"}\n'
`, cwdFile, argsFile, stdinFile))

	claudeStub := execstub.Write(t, binDir, "claude", `#!/bin/sh
cat >/dev/null
printf '{"type":"assistant","message":{"id":"msg_c1","role":"assistant","content":[{"type":"text","text":"Claude CLI side answer."}]}}\n'
printf '{"type":"result","subtype":"success","is_error":false,"result":"Claude CLI side answer."}\n'
`)

	opencodeStub := execstub.Write(t, binDir, "opencode", `#!/bin/sh
cat >/dev/null
printf '{"type":"text","sessionID":"ses_oc_side","part":{"id":"prt_1","type":"text","text":"OpenCode CLI side answer."}}\n'
printf '{"type":"step_finish","part":{"reason":"stop"}}\n'
`)

	svc.sideChatBinResolver = func(cliRuntime, _ string) (string, bool, string) {
		switch cliRuntime {
		case string(RuntimeCodex):
			return codexStub, false, ""
		case string(RuntimeClaudeCode):
			return claudeStub, false, ""
		case string(RuntimeOpenCode):
			return opencodeStub, false, ""
		default:
			return "", false, "missing"
		}
	}

	info := createSandboxSession(t, svc, string(RuntimeCodex), root, "local")
	_, _, _ = svc.store.Update(info.ID, func(r *SessionRecord) {
		r.Runtime = string(RuntimeCodex)
		r.ProviderID = string(RuntimeCodex)
		r.ModelID = "gpt-5.4"
		r.ExternalID = "thr_main_pinned"
		r.Turns = []MessageTurn{
			{Info: MessageInfo{ID: "m1", Role: "user"}, Parts: []MessagePart{{ID: "p1", Type: "text", Text: "Explain auth token flow"}}},
			{Info: MessageInfo{ID: "m2", Role: "assistant"}, Parts: []MessagePart{{ID: "p2", Type: "text", Text: "Tokens are verified per request."}}},
		}
	})

	// Hold turnMu + procs[id] to simulate an active busy main turn.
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

	// 1. Follow-session local CLI (codex).
	w := httptest.NewRecorder()
	svc.handleSessionSubroutes(w, httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/"+info.ID+"/side-chat?directory="+root, strings.NewReader(`{"question":"Where is the token verified?"}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 from local codex side chat, got %d: %s", w.Code, w.Body.String())
	}
	var resp SideChatResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Answer != "Codex read-only side answer." || resp.ProviderID != string(RuntimeCodex) || resp.ModelID != "gpt-5.4" {
		t.Fatalf("unexpected codex side-chat response: %+v", resp)
	}

	gotCwd, err := os.ReadFile(cwdFile)
	if err != nil {
		t.Fatalf("read cwd file: %v", err)
	}
	if normalizeComparePath(strings.TrimSpace(string(gotCwd))) == normalizeComparePath(root) {
		t.Fatalf("side-chat CLI must run in an isolated empty temp dir, not workspace root %q", root)
	}
	gotArgsBytes, _ := os.ReadFile(argsFile)
	gotArgs := strings.Split(strings.TrimSpace(string(gotArgsBytes)), "\n")
	if !slices.Contains(gotArgs, "read-only") || slices.Contains(gotArgs, "resume") || slices.Contains(gotArgs, "thr_main_pinned") {
		t.Fatalf("expected stateless read-only codex args, got: %v", gotArgs)
	}
	gotStdin, _ := os.ReadFile(stdinFile)
	if !strings.Contains(string(gotStdin), "currently running in parallel") || !strings.Contains(string(gotStdin), "Where is the token verified?") {
		t.Fatalf("expected snapshot + busy guard + question on stdin, got:\n%s", string(gotStdin))
	}

	// 2. Explicit pinned local CLI override (claude-code) on the same busy session.
	wClaude := httptest.NewRecorder()
	svc.handleSessionSubroutes(wClaude, httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/"+info.ID+"/side-chat?directory="+root, strings.NewReader(`{"question":"Summarize","providerID":"claude-code","modelID":"claude-sonnet-4-6","runtime":"claude-code"}`)))
	if wClaude.Code != http.StatusOK {
		t.Fatalf("expected 200 from pinned claude-code side chat, got %d: %s", wClaude.Code, wClaude.Body.String())
	}
	var claudeResp SideChatResponse
	_ = json.Unmarshal(wClaude.Body.Bytes(), &claudeResp)
	if claudeResp.Answer != "Claude CLI side answer." || claudeResp.ProviderID != string(RuntimeClaudeCode) || claudeResp.ModelID != "claude-sonnet-4-6" {
		t.Fatalf("unexpected claude-code side-chat response: %+v", claudeResp)
	}

	// 3. Explicit local OpenCode CLI override.
	wOC := httptest.NewRecorder()
	svc.handleSessionSubroutes(wOC, httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/"+info.ID+"/side-chat?directory="+root, strings.NewReader(`{"question":"Check","providerID":"opencode","modelID":"anthropic/claude-sonnet-4","runtime":"opencode"}`)))
	if wOC.Code != http.StatusOK {
		t.Fatalf("expected 200 from opencode CLI side chat, got %d: %s", wOC.Code, wOC.Body.String())
	}
	var ocResp SideChatResponse
	_ = json.Unmarshal(wOC.Body.Bytes(), &ocResp)
	if ocResp.Answer != "OpenCode CLI side answer." || ocResp.ProviderID != string(RuntimeOpenCode) {
		t.Fatalf("unexpected opencode CLI side-chat response: %+v", ocResp)
	}

	// Main session transcript & ExternalID must remain completely untouched.
	after, _ := svc.store.Get(info.ID)
	if len(after.Turns) != 2 || after.ExternalID != "thr_main_pinned" {
		t.Fatalf("side chat mutated main session: turns=%d externalID=%q", len(after.Turns), after.ExternalID)
	}
}

func TestHandleSessionSideChatCLICancelTerminatesProcess(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	svc := NewService(root, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	slowStub := execstub.Write(t, t.TempDir(), "codex", "#!/bin/sh\ncat >/dev/null\nsleep 30\n")
	svc.sideChatBinResolver = func(_, _ string) (string, bool, string) {
		return slowStub, false, ""
	}
	info := createSandboxSession(t, svc, string(RuntimeCodex), root, "local")
	_, _, _ = svc.store.Update(info.ID, func(r *SessionRecord) {
		r.Runtime = string(RuntimeCodex)
		r.ProviderID = string(RuntimeCodex)
		r.ModelID = "gpt-5.4"
	})

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	req := httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/"+info.ID+"/side-chat?directory="+root, strings.NewReader(`{"question":"slow"}`)).WithContext(ctx)
	w := httptest.NewRecorder()
	started := time.Now()
	svc.handleSessionSubroutes(w, req)
	elapsed := time.Since(started)
	if elapsed > 5*time.Second {
		t.Fatalf("canceled side-chat CLI took too long to terminate: %v", elapsed)
	}
	if w.Code != 499 {
		t.Fatalf("expected 499 on canceled CLI side chat, got %d: %s", w.Code, w.Body.String())
	}

	// Partial text followed by non-zero exit without turn completion must fail, not return a truncated 200.
	crashStub := execstub.Write(t, t.TempDir(), "codex-crash", `#!/bin/sh
cat >/dev/null
printf '{"type":"item.updated","item":{"id":"m1","type":"agent_message","text":"Half-written"}}\n'
echo "upstream connection reset" >&2
exit 1
`)
	svc.sideChatBinResolver = func(_, _ string) (string, bool, string) {
		return crashStub, false, ""
	}
	wCrash := httptest.NewRecorder()
	svc.handleSessionSubroutes(wCrash, httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/"+info.ID+"/side-chat?directory="+root, strings.NewReader(`{"question":"crash"}`)))
	if wCrash.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 for crashed CLI with partial output, got %d: %s", wCrash.Code, wCrash.Body.String())
	}
	if !strings.Contains(wCrash.Body.String(), "upstream connection reset") {
		t.Fatalf("expected stderr error message in crash response, got: %s", wCrash.Body.String())
	}
}

func TestSideChatDenyAllHooks(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	svc := NewService(root, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	svc.SetHookBaseURL("http://127.0.0.1:5400")
	info := createSandboxSession(t, svc, string(RuntimeAntigravity), root, "local")

	// 1. Antigravity deny-all side-chat hook denies bash/read tools immediately
	// without creating pending approvals, while allowing control passthrough (finish).
	_, agyToken, revokeAgy := svc.issueSideChatHookCredential(string(RuntimeAntigravity), info.ID, "msg_side_1")
	defer revokeAgy()
	reqAgy := httptest.NewRequest(http.MethodPost, hookPreToolPath, strings.NewReader(`{"conversationId":"conv_side","stepIdx":0,"toolCall":{"name":"run_command","args":{"CommandLine":"ls"}}}`))
	reqAgy.RemoteAddr = "127.0.0.1:43210"
	reqAgy.Header.Set("Authorization", "Bearer "+agyToken)
	reqAgy.Header.Set(agyhook.HeaderSession, info.ID)
	wAgy := httptest.NewRecorder()
	svc.handleHookPreTool(wAgy, reqAgy)
	if wAgy.Code != http.StatusOK || !strings.Contains(wAgy.Body.String(), `"decision":"deny"`) {
		t.Fatalf("expected agy side-chat tool call denied, got %d: %s", wAgy.Code, wAgy.Body.String())
	}
	reqFinish := httptest.NewRequest(http.MethodPost, hookPreToolPath, strings.NewReader(`{"conversationId":"conv_side","stepIdx":1,"toolCall":{"name":"finish","args":{}}}`))
	reqFinish.RemoteAddr = "127.0.0.1:43210"
	reqFinish.Header.Set("Authorization", "Bearer "+agyToken)
	reqFinish.Header.Set(agyhook.HeaderSession, info.ID)
	wFinish := httptest.NewRecorder()
	svc.handleHookPreTool(wFinish, reqFinish)
	if wFinish.Code != http.StatusOK || !strings.Contains(wFinish.Body.String(), `"decision":"auto_approve"`) {
		t.Fatalf("expected agy finish passthrough allowed, got %d: %s", wFinish.Code, wFinish.Body.String())
	}

	// 2. Claude Code deny-all side-chat hook denies even in plan mode.
	_, claudeToken, revokeClaude := svc.issueSideChatHookCredential(string(RuntimeClaudeCode), info.ID, "msg_side_2")
	defer revokeClaude()
	reqClaude := httptest.NewRequest(http.MethodPost, claudeHookPreToolPath, strings.NewReader(`{"session_id":"c_side","permission_mode":"plan","hook_event_name":"PreToolUse","tool_name":"Read","tool_input":{"file_path":"/etc/passwd"}}`))
	reqClaude.RemoteAddr = "127.0.0.1:43211"
	reqClaude.Header.Set("Authorization", "Bearer "+claudeToken)
	reqClaude.Header.Set(agyhook.HeaderSession, info.ID)
	wClaude := httptest.NewRecorder()
	svc.handleClaudeHookPreTool(wClaude, reqClaude)
	if wClaude.Code != http.StatusOK || !strings.Contains(wClaude.Body.String(), `"permissionDecision":"deny"`) {
		t.Fatalf("expected claude side-chat tool call denied even in plan mode, got %d: %s", wClaude.Code, wClaude.Body.String())
	}

	// 3. Gemini CLI deny-all side-chat hook denies immediately.
	_, gemToken, revokeGem := svc.issueSideChatHookCredential(string(RuntimeGeminiCLI), info.ID, "msg_side_3")
	defer revokeGem()
	reqGem := httptest.NewRequest(http.MethodPost, geminiHookPreToolPath, strings.NewReader(`{"session_id":"g_side","tool_name":"read_file","tool_input":{"path":"README.md"}}`))
	reqGem.RemoteAddr = "127.0.0.1:43212"
	reqGem.Header.Set("Authorization", "Bearer "+gemToken)
	reqGem.Header.Set(agyhook.HeaderSession, info.ID)
	wGem := httptest.NewRecorder()
	svc.handleGeminiHookPreTool(wGem, reqGem)
	if wGem.Code != http.StatusOK || !strings.Contains(wGem.Body.String(), `"decision":"deny"`) {
		t.Fatalf("expected gemini side-chat tool call denied, got %d: %s", wGem.Code, wGem.Body.String())
	}
}

func TestBuildSideChatCLIArgsReadOnlyAndStateless(t *testing.T) {
	t.Parallel()
	claudeArgs := buildSideChatCLIArgs(string(RuntimeClaudeCode), "claude-code", "claude-sonnet-4-6", false, []string{"--settings", "{}"})
	if !slices.Contains(claudeArgs, "plan") || slices.Contains(claudeArgs, "--resume") {
		t.Fatalf("unexpected claude side-chat args: %v", claudeArgs)
	}
	agySuffixed := buildSideChatCLIArgs(string(RuntimeAntigravity), "antigravity", "gemini-4-neon-xhigh", false, nil)
	if !slices.Contains(agySuffixed, "gemini-4-neon-xhigh") || slices.Contains(agySuffixed, "--effort") || slices.Contains(agySuffixed, "--conversation") {
		t.Fatalf("unexpected agy suffixed side-chat args: %v", agySuffixed)
	}
	cbArgs := buildSideChatCLIArgs(string(RuntimeCodeBuddy), "codebuddy", "glm-5.3", false, nil)
	if !slices.Contains(cbArgs, "--tools") || !slices.Contains(cbArgs, "--no-session-persistence") || !slices.Contains(cbArgs, "--strict-mcp-config") {
		t.Fatalf("unexpected codebuddy side-chat args: %v", cbArgs)
	}
	qoderArgs := buildSideChatCLIArgs(string(RuntimeQoder), "qoder", "auto", false, nil)
	if !slices.Contains(qoderArgs, sideChatQoderDisallowedAll) {
		t.Fatalf("expected expanded disallowed tools for qoder side chat, got: %v", qoderArgs)
	}
	codexPro := buildSideChatCLIArgs(string(RuntimeCodex), "codex", "gpt-5-pro", false, nil)
	if !slices.Contains(codexPro, "read-only") || slices.Contains(codexPro, `model_reasoning_effort="low"`) {
		t.Fatalf("expected codex pro effort clamped above low and read-only sandbox, got: %v", codexPro)
	}
	ocArgs := buildSideChatCLIArgs(string(RuntimeOpenCode), "opencode", "anthropic/claude-sonnet-4", false, nil)
	if !slices.Contains(ocArgs, "plan") || slices.Contains(ocArgs, "--variant") || slices.Contains(ocArgs, "-s") {
		t.Fatalf("unexpected opencode CLI side-chat args: %v", ocArgs)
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
