package runner

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hoxiai/hoxi/internal/llm"
)

func TestSessionContextInjectionAndNativeCLIDedup(t *testing.T) {
	tmp := t.TempDir()
	svc := NewService(tmp, nil, nil, filepath.Join(tmp, "runner-sessions.json"))
	t.Cleanup(svc.CloseAll)
	rec := SessionRecord{ID: "ses_bound", Runtime: string(RuntimeClaudeCode), ProjectDir: tmp, WorktreePath: tmp}
	current := "<target>alpha</target>"
	svc.SetSessionContextResolver(func(sessionID, dir string) string {
		if sessionID == rec.ID && dir == tmp {
			return "  " + current + "\n"
		}
		return ""
	})
	if svc.hasSessionContext("ses_unbound", tmp) || !svc.hasSessionContext(rec.ID, tmp) {
		t.Fatal("unexpected adoption decision")
	}
	const caller = "Preserve the public API."
	turn := func() (string, string) {
		prefix := svc.turnCallerSystem(rec, "build", llm.AgentSpec{}, caller, false).text
		return prefix, svc.nativeCLISystemForTurn(rec, prefix, buildTurnSystemPrompt(rec, prefix))
	}
	prefix, full := turn()
	if prefix != current+"\n\n"+caller || !strings.Contains(full, "hoxi code-index") || !strings.Contains(full, prefix) {
		t.Fatalf("unexpected first system: %s", full)
	}
	if got := svc.restoredCallerSystem(rec, "build", prefix).text; got != prefix {
		t.Fatalf("duplicated resolver on resume: %q", got)
	}
	svc.recordCLISystemDelivered(rec.ID, rec.Runtime, prefix)
	rec.ExternalID = "cld_conv_1"
	if _, resumed := turn(); resumed != "" {
		t.Fatalf("identical resumed turn re-sent %q", resumed)
	}
	current = "<target>beta</target>"
	if _, changed := turn(); changed != current {
		t.Fatalf("expected only the changed target, got %q", changed)
	}
	svc.SetSessionContextResolver(nil)
	if got, _ := turn(); got != caller || svc.hasSessionContext(rec.ID, tmp) {
		t.Fatalf("resolver not cleared: %s", got)
	}
}

func TestNativeCLISystemSectionDedupPersistsAcrossRestartAndHotReload(t *testing.T) {
	storeDir := filepath.Join(t.TempDir(), "sessions")
	ws := t.TempDir()
	svc := NewService(ws, nil, nil, storeDir)
	t.Cleanup(svc.CloseAll)
	rec := SessionRecord{ID: "ses_cli", Runtime: string(RuntimeClaudeCode), ProjectDir: ws, WorktreePath: ws, SandboxMode: "local"}
	if err := svc.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	const rules = "<mode_rules>\n### Rules\nLine A\n\n### Schema\nLine B\n</mode_rules>"
	workspace := "Workspace context for this session:\n- Primary folder: " + ws
	const v1, v2 = "<target>V1</target>", "<target>V2</target>"
	first := strings.Join([]string{rules, v1, workspace}, "\n\n")
	svc.recordCLISystemDeliveredForTurn(rec, first)
	if _, _, err := svc.store.UpdateMetadata(rec.ID, func(sm *SessionMetadata) { sm.ExternalID = "cld_thread_42" }); err != nil {
		t.Fatal(err)
	}
	svc.store.FlushSession(rec.ID)
	restarted := NewService(ws, nil, nil, storeDir)
	t.Cleanup(restarted.CloseAll)
	second := strings.Join([]string{rules, v2, workspace}, "\n\n")
	for _, step := range []struct{ caller, want string }{
		{first, ""}, {second, v2}, {v2 + "\n\n" + workspace, ""}, {second, ""}, {first, v1},
	} {
		loaded, ok := restarted.store.Get(rec.ID)
		if !ok {
			t.Fatal("expected session reloaded after restart")
		}
		got := restarted.nativeCLISystemForTurn(loaded, step.caller, buildTurnSystemPrompt(loaded, step.caller))
		if got != step.want {
			t.Fatalf("after restart for %q got %q, want %q", step.caller, got, step.want)
		}
		restarted.recordCLISystemDeliveredForTurn(loaded, step.caller)
	}
}

func TestSessionContextModeAndRuntimePromptOwnership(t *testing.T) {
	const rules = "<mode_rules>Review sources</mode_rules>"
	const packaged = "<runtime>Generated files</runtime>"
	const stable = "<target>fixture</target>\n\nWorkspace context"
	rec := SessionRecord{ID: "ses_override", WorktreePath: t.TempDir(), Runtime: string(RuntimeNative)}
	svc := NewService(rec.WorktreePath, nil, nil, filepath.Join(t.TempDir(), "sessions"))
	t.Cleanup(svc.CloseAll)
	spec := llm.AgentSpec{Mode: "primary", Prompt: rules, BuiltIn: true}
	caller := packaged + "\n\n" + stable
	if got := svc.turnCallerSystem(rec, "review-source", spec, caller, false).text; got != caller {
		t.Fatalf("without an extension, mode and tags must be opaque: %q", got)
	}
	sections := []SessionContextSection{
		{Tag: "runtime", Suppress: func(mode, prompt string) bool { return mode == "review-source" || prompt == rules }},
		{Tag: "target", Resolve: func(_, _ string) string {
			t.Fatal("mixed a new binding into an existing snapshot")
			return ""
		}},
	}
	svc.SetSessionContextPolicy(SessionContextPolicy{Sections: sections})
	sections[0].Suppress = nil // caller-owned slice cannot mutate the installed policy
	for _, tt := range []struct {
		runtime RuntimeType
		daemon  bool
		want    string
	}{
		{RuntimeOpenCode, true, stable},
		{RuntimeOpenCode, false, rules + "\n\n" + stable},
		{RuntimeClaudeCode, false, rules + "\n\n" + stable},
		{RuntimeNative, false, stable},
	} {
		rec.Runtime = string(tt.runtime)
		got := svc.turnCallerSystem(rec, "alias", spec, caller+"\n\n"+packaged, tt.daemon).text
		if got != tt.want || svc.turnCallerSystem(rec, "alias", spec, got, tt.daemon).text != got {
			t.Fatalf("runtime=%s daemon=%v: got %q, want %q exactly once", tt.runtime, tt.daemon, got, tt.want)
		}
	}
}

func TestSessionContextNativeSubmitAndLedgerRecovery(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	ws := t.TempDir()
	svc := NewService(ws, nil, nil, filepath.Join(t.TempDir(), "sessions"))
	t.Cleanup(svc.CloseAll)
	engine := &multiTurnCaptureEngine{}
	svc.SetNativeEngine(engine)
	rec := SessionRecord{ID: "ses_policy", Runtime: string(RuntimeNative), ProjectDir: ws, WorktreePath: ws, Mode: "build", ProviderID: "offline", ModelID: "offline"}
	if err := svc.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	const runtimeBlock = "<runtime>Installed</runtime>"
	const target = "<target>local</target>"
	calls := 0
	svc.SetSessionContextPolicy(SessionContextPolicy{
		HasContext: func(id string) bool { return id == "ses_external" },
		Sections: []SessionContextSection{
			{Tag: "runtime", Suppress: func(mode, _ string) bool { return mode == "plan" }, Resolve: func(_, _ string) string {
				t.Fatal("suppressed resolver was called")
				return ""
			}},
			{Tag: "target", NativeWorkflowGuidance: "trusted instructions", Resolve: func(id, dir string) string {
				if id != rec.ID || dir != ws {
					t.Fatalf("wrong scope: %q %q", id, dir)
				}
				calls++
				return target
			}},
		},
	})
	if !svc.hasSessionContext("ses_external", ws) || svc.hasSessionContext(rec.ID, ws) || calls != 0 {
		t.Fatal("adoption probe should not render a prompt")
	}
	body := PromptRequest{Text: "/review files", System: runtimeBlock + "\n\nworkspace"}
	if st, err := svc.startPrompt(t.Context(), rec.ID, t.TempDir(), body); st != http.StatusForbidden || err == nil || calls != 0 {
		t.Fatalf("foreign directory: status=%d err=%v resolutions=%d", st, err, calls)
	}
	ch, unsubscribe := svc.Subscribe(rec.ID)
	defer unsubscribe()
	if st, err := svc.startPrompt(t.Context(), rec.ID, ws, body); st != http.StatusOK || err != nil {
		t.Fatalf("start: %d %v", st, err)
	}
	waitForRunnerSessionIdle(t, ch)
	if calls != 1 {
		t.Fatalf("expected one resolution on submit, got %d", calls)
	}
	entry := InflightTurnEntry{SessionID: rec.ID, Mode: "plan", CallerSystem: runtimeBlock + "\n\n" + target + "\n\nworkspace", PromptText: "resume"}
	if err := svc.resumeNativeTurnFromLedger(t.Context(), rec, entry); err != nil {
		t.Fatal(err)
	}
	waitForRunnerSessionIdle(t, ch)
	engine.mu.Lock()
	defer engine.mu.Unlock()
	if calls != 1 || len(engine.reqs) != 2 {
		t.Fatalf("expected replay without another live binding: resolutions=%d requests=%d", calls, len(engine.reqs))
	}
	for _, req := range engine.reqs {
		if req.WorkflowGuidance != "trusted instructions" || strings.Contains(req.System, req.WorkflowGuidance) {
			t.Fatal("native workflow guidance must travel separately on submit and recovery")
		}
		if req.Mode != "plan" || strings.Contains(req.System, runtimeBlock) || strings.Count(req.System, target) != 1 || !strings.Contains(req.System, target+"\n\nworkspace") {
			t.Fatalf("unexpected %q system: %s", req.Mode, req.System)
		}
	}
}
