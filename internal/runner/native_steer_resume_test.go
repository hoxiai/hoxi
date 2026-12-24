package runner

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/llm"
	"github.com/hoxiai/hoxi/internal/statusbar"
	"github.com/hoxiai/hoxi/internal/worktree"
)

type scriptedNativeEngine struct {
	runFn func(ctx context.Context, req NativeTurnRequest) error
}

func (e *scriptedNativeEngine) RunTurn(ctx context.Context, req NativeTurnRequest) error {
	return e.runFn(ctx, req)
}

func (e *scriptedNativeEngine) Summarize(_ context.Context, _, _, transcript string) (string, error) {
	return "Summary: " + transcript, nil
}

func TestNativeSteerDuringApprovalAndDisconnectIdempotency(t *testing.T) {
	repoDir := initTestGitRepo(t)
	stateRoot := t.TempDir()
	storeDir := filepath.Join(stateRoot, "sessions")
	t.Setenv("HOME", stateRoot)

	wtMgr := worktree.NewManager(repoDir)
	svc := NewService(repoDir, wtMgr, statusbar.NewTracker(), storeDir)
	defer svc.CloseAll()

	var gatedExecCount atomic.Int32
	var steeredSeen atomic.Bool
	approvalAsked := make(chan struct{}, 1)

	svc.SetNativeEngine(&scriptedNativeEngine{
		runFn: func(ctx context.Context, req NativeTurnRequest) error {
			callID := "call_gated_1"
			partID := "tool_1"
			inRaw := json.RawMessage(`{"command":"echo gated_step"}`)
			req.Emit(NativeEvent{
				Kind: NativeEventToolRunning, Step: 1, PartID: partID, CallID: callID,
				ToolName: "bash", Input: map[string]any{"command": "echo gated_step"},
			})
			select {
			case approvalAsked <- struct{}{}:
			default:
			}
			permErr := req.PermissionHook(ctx, NativePermissionRequest{
				SessionID: req.SessionID,
				CallID:    callID,
				ToolName:  "bash",
				Input:     inRaw,
				ForceAsk:  true,
			})
			if permErr == nil {
				gatedExecCount.Add(1)
				req.Emit(NativeEvent{Kind: NativeEventToolCompleted, Step: 1, PartID: partID, CallID: callID, ToolName: "bash", Text: "executed"})
			} else {
				req.Emit(NativeEvent{Kind: NativeEventToolError, Step: 1, PartID: partID, CallID: callID, ToolName: "bash", ErrorText: permErr.Error()})
			}

			items := req.SteerDrainItems()
			for _, it := range items {
				if strings.Contains(it.Prompt, "instead inspect git status safely") {
					steeredSeen.Store(true)
				}
			}
			req.Emit(NativeEvent{Kind: NativeEventTextStart, Step: 2, PartID: "txt_2"})
			reply := "Completed steered safe inspection."
			req.Emit(NativeEvent{Kind: NativeEventTextDelta, Step: 2, PartID: "txt_2", Text: reply})
			req.Emit(NativeEvent{Kind: NativeEventTextEnd, Step: 2, PartID: "txt_2", Text: reply})
			req.Emit(NativeEvent{Kind: NativeEventTurnFinish, Step: 2, Finish: "stop"})
			return nil
		},
	})

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	info := createSandboxSession(t, svc, string(RuntimeNative), repoDir, "local")

	initBody := `{"text":"run gated step","clientRequestId":"mob-init-1"}`
	r1 := httptest.NewRecorder()
	mux.ServeHTTP(r1, httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async", strings.NewReader(initBody)))
	if r1.Code != http.StatusOK {
		t.Fatalf("initial prompt = %d %s", r1.Code, r1.Body.String())
	}

	select {
	case <-approvalAsked:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for permission gate")
	}
	var permID string
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
		svc.gate.mu.Lock()
		for id := range svc.gate.pending {
			permID = id
		}
		svc.gate.mu.Unlock()
		if permID != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if permID == "" {
		t.Fatal("expected pending approval entry in gate")
	}

	// A picker in another window can still believe this session is idle.
	forward := httptest.NewRecorder()
	path := "/api/hoxi/runner/sessions/" + info.ID + "/prompt_async?directory=" + url.QueryEscape(repoDir)
	mux.ServeHTTP(forward, httptest.NewRequest(http.MethodPost, path, strings.NewReader(
		`{"text":"quoted reply","forwarded":true,"clientRequestId":"forward-1","model":{"providerID":"test","modelID":"chat"}}`)))
	if forward.Code != http.StatusConflict || !strings.Contains(forward.Body.String(), "forward_target_busy") || !svc.HasPendingApproval(info.ID) {
		t.Fatalf("forward must not supersede an approval: %d %s", forward.Code, forward.Body.String())
	}
	if _, found := svc.lookupPromptReceipt(info.ID, "forward-1"); found {
		t.Fatal("rejected forward was admitted")
	}

	r1Dup := httptest.NewRecorder()
	mux.ServeHTTP(r1Dup, httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async", strings.NewReader(initBody)))
	if r1Dup.Code != http.StatusOK || r1Dup.Header().Get("X-Hoxi-Deduplicated") != "true" {
		t.Fatalf("expected deduplicated initial retry, got %d hdr=%q body=%s", r1Dup.Code, r1Dup.Header().Get("X-Hoxi-Deduplicated"), r1Dup.Body.String())
	}

	steerBody := `{"text":"skip gated step; instead inspect git status safely","clientRequestId":"mob-steer-1"}`
	rSteer := httptest.NewRecorder()
	mux.ServeHTTP(rSteer, httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async", strings.NewReader(steerBody)))
	if rSteer.Code != http.StatusOK {
		t.Fatalf("steer prompt = %d %s", rSteer.Code, rSteer.Body.String())
	}

	rSteerDup := httptest.NewRecorder()
	mux.ServeHTTP(rSteerDup, httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async", strings.NewReader(steerBody)))
	if rSteerDup.Code != http.StatusOK || rSteerDup.Header().Get("X-Hoxi-Deduplicated") != "true" {
		t.Fatalf("expected deduplicated steer retry, got %d hdr=%q", rSteerDup.Code, rSteerDup.Header().Get("X-Hoxi-Deduplicated"))
	}

	for deadline := time.Now().Add(4 * time.Second); svc.isSessionBusy(info.ID) && time.Now().Before(deadline); {
		time.Sleep(15 * time.Millisecond)
	}
	if svc.isSessionBusy(info.ID) {
		t.Fatal("expected session to become idle after steered turn finished")
	}
	if got := gatedExecCount.Load(); got != 0 {
		t.Fatalf("gated tool executed %d times despite Steer superseding approval!", got)
	}
	if !steeredSeen.Load() {
		t.Fatal("expected Step 2 to receive steered prompt at safe boundary")
	}

	latePerm := httptest.NewRecorder()
	mux.ServeHTTP(latePerm, httptest.NewRequest(http.MethodPost, "/api/hoxi/permission/"+permID+"/reply", strings.NewReader(`{"reply":"once","clientRequestId":"mob-late-perm"}`)))
	if latePerm.Code == http.StatusOK {
		t.Fatalf("expected superseded approval reply to be rejected (404/409), got 200")
	}

	rec, ok := svc.Store().Get(info.ID)
	if !ok || len(rec.Turns) != 4 {
		t.Fatalf("expected 4 chronological turns [u1, a1, u2, a2], got %d", len(rec.Turns))
	}
	if rec.Turns[0].Info.Role != "user" || rec.Turns[1].Info.Role != "assistant" ||
		rec.Turns[2].Info.Role != "user" || rec.Turns[3].Info.Role != "assistant" {
		t.Fatalf("unexpected turn role order: %s, %s, %s, %s",
			rec.Turns[0].Info.Role, rec.Turns[1].Info.Role, rec.Turns[2].Info.Role, rec.Turns[3].Info.Role)
	}
}

func TestNativeLedgerResumeAfterToolWriteDoesNotReExecuteWrite(t *testing.T) {
	repoDir := initTestGitRepo(t)
	stateRoot := t.TempDir()
	storeDir := filepath.Join(stateRoot, "sessions")
	t.Setenv("HOME", stateRoot)

	targetFile := filepath.Join(repoDir, "migrated_output.txt")
	var writeCount atomic.Int32
	step2Blocking := make(chan struct{})

	wtMgr1 := worktree.NewManager(repoDir)
	svc1 := NewService(repoDir, wtMgr1, statusbar.NewTracker(), storeDir)
	svc1.SetNativeEngine(&scriptedNativeEngine{
		runFn: func(ctx context.Context, req NativeTurnRequest) error {
			writeCount.Add(1)
			if err := os.WriteFile(targetFile, []byte("written-once\n"), 0o644); err != nil {
				return err
			}
			req.Emit(NativeEvent{
				Kind: NativeEventToolCompleted, Step: 1, PartID: "prt_w1", CallID: "call_w1",
				ToolName: "write", Title: "migrated_output.txt",
				Input: map[string]any{"filePath": "migrated_output.txt"},
				Text:  "wrote 13 bytes to migrated_output.txt",
			})
			close(step2Blocking)
			<-ctx.Done()
			return ctx.Err()
		},
	})

	info := createSandboxSession(t, svc1, string(RuntimeNative), repoDir, "local")
	if status, err := svc1.startPrompt(context.Background(), info.ID, repoDir, PromptRequest{
		Text:            "create migrated_output.txt and verify it",
		ClientRequestID: "req-resume-write-1",
	}); err != nil || status != http.StatusOK {
		t.Fatalf("startPrompt = (%d, %v)", status, err)
	}

	select {
	case <-step2Blocking:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Step 1 write completion")
	}

	svc1.PrepareForRestart(context.Background())

	var sawCompletedWriteInHistory atomic.Bool
	wtMgr2 := worktree.NewManager(repoDir)
	svc2 := NewService(repoDir, wtMgr2, statusbar.NewTracker(), storeDir)
	defer svc2.CloseAll()

	svc2.SetNativeEngine(&scriptedNativeEngine{
		runFn: func(_ context.Context, req NativeTurnRequest) error {
			for _, m := range req.History {
				for _, b := range m.Content {
					if b.Type == "tool_result" && b.ToolUseID == "call_w1" && strings.Contains(b.Text, "wrote 13 bytes") {
						sawCompletedWriteInHistory.Store(true)
					}
				}
			}
			req.Emit(NativeEvent{Kind: NativeEventTextStart, Step: 1, PartID: "txt_resumed"})
			req.Emit(NativeEvent{Kind: NativeEventTextDelta, Step: 1, PartID: "txt_resumed", Text: "Verified existing migrated_output.txt after restart."})
			req.Emit(NativeEvent{Kind: NativeEventTextEnd, Step: 1, PartID: "txt_resumed", Text: "Verified existing migrated_output.txt after restart."})
			req.Emit(NativeEvent{Kind: NativeEventTurnFinish, Step: 1, Finish: "stop"})
			return nil
		},
	})

	svc2.ResumeInterruptedTurns(context.Background())
	for deadline := time.Now().Add(4 * time.Second); svc2.isSessionBusy(info.ID) && time.Now().Before(deadline); {
		time.Sleep(15 * time.Millisecond)
	}
	if svc2.isSessionBusy(info.ID) {
		t.Fatal("expected resumed native session to complete and become idle")
	}
	if got := writeCount.Load(); got != 1 {
		t.Fatalf("expected mutating write tool to run exactly once across restart, got %d", got)
	}
	if !sawCompletedWriteInHistory.Load() {
		t.Fatal("expected resumed NativeTurnRequest.History to contain Step 1 completed write tool_result")
	}
}

const missingResponsesReasoningItem = "HTTP 404: 上游返回 404: Item with id 'rs_test123' not found. Items are not persisted when `store` is set to false. Try again with `store` set to true, or remove this item from your input."

func TestNativeRetryStripsPoisonedSignaturesAndResumesReadOnlyProgressInPlace(t *testing.T) {
	t.Run("InvalidThinkingSignature", func(t *testing.T) {
		testNativeRetryStripsPoisonedSignature(t, PromptModel{ProviderID: "subapi", ModelID: "antigravity-claude-opus-5-5-high"}, &llm.StreamHTTPError{
			StatusCode: http.StatusBadRequest,
			Message:    `HTTP 400: {"type":"error","error":{"type":"invalid_request_error","message":"messages.1.content.0: Invalid 'signature' in 'thinking' block"}}`,
		})
	})
	t.Run("MissingResponsesReasoningItem", func(t *testing.T) {
		testNativeRetryStripsPoisonedSignature(t, PromptModel{ProviderID: "responses-provider", ModelID: "gpt-6.2-sol"}, &llm.StreamHTTPError{
			StatusCode: http.StatusNotFound,
			Message:    missingResponsesReasoningItem,
		})
	})
}

func testNativeRetryStripsPoisonedSignature(t *testing.T, model PromptModel, streamErr error) {
	t.Helper()
	repoDir := initTestGitRepo(t)
	stateRoot := t.TempDir()
	storeDir := filepath.Join(stateRoot, "sessions")
	t.Setenv("HOME", stateRoot)

	wtMgr := worktree.NewManager(repoDir)
	svc := NewService(repoDir, wtMgr, statusbar.NewTracker(), storeDir)
	defer svc.CloseAll()

	var step1ReadRuns atomic.Int32
	var callSeq atomic.Int32
	var sawPoisonedSigOnRetry atomic.Bool
	var sawPartialTextOnRetry atomic.Bool
	var sawCompletedReadOnRetry atomic.Bool

	svc.SetNativeEngine(&scriptedNativeEngine{
		runFn: func(_ context.Context, req NativeTurnRequest) error {
			n := callSeq.Add(1)
			if n == 1 {
				step1ReadRuns.Add(1)
				req.Emit(NativeEvent{
					Kind:      NativeEventThinkingEnd,
					Step:      1,
					PartID:    "prt_think_bad",
					Text:      "Inspecting repository layout",
					Signature: "poisoned_proxy_sig",
				})
				req.Emit(NativeEvent{Kind: NativeEventTextStart, Step: 1, PartID: "txt_before_error"})
				req.Emit(NativeEvent{Kind: NativeEventTextDelta, Step: 1, PartID: "txt_before_error", Text: "I found the project README."})
				req.Emit(NativeEvent{Kind: NativeEventTextEnd, Step: 1, PartID: "txt_before_error", Text: "I found the project README."})
				req.Emit(NativeEvent{
					Kind:     NativeEventToolCompleted,
					Step:     1,
					PartID:   "prt_read_1",
					CallID:   "call_read_1",
					ToolName: "read",
					Title:    "README.md",
					Input:    map[string]any{"filePath": "README.md"},
					Text:     "# Hoxi Architecture",
				})
				return streamErr
			}
			for _, m := range req.History {
				for _, b := range m.Content {
					if b.Type == "thinking" && b.Signature == "poisoned_proxy_sig" {
						sawPoisonedSigOnRetry.Store(true)
					}
					if b.Type == "text" && b.Text == "I found the project README." {
						sawPartialTextOnRetry.Store(true)
					}
					if b.Type == "tool_result" && b.ToolUseID == "call_read_1" && b.Text == "# Hoxi Architecture" {
						sawCompletedReadOnRetry.Store(true)
					}
				}
			}
			req.Emit(NativeEvent{Kind: NativeEventTextStart, Step: 2, PartID: "txt_done"})
			req.Emit(NativeEvent{Kind: NativeEventTextDelta, Step: 2, PartID: "txt_done", Text: "Analysis finished cleanly."})
			req.Emit(NativeEvent{Kind: NativeEventTextEnd, Step: 2, PartID: "txt_done", Text: "Analysis finished cleanly."})
			req.Emit(NativeEvent{Kind: NativeEventTurnFinish, Step: 2, Finish: "stop"})
			return nil
		},
	})

	info := createSandboxSession(t, svc, string(RuntimeNative), repoDir, "local")
	if st, err := svc.startPrompt(context.Background(), info.ID, repoDir, PromptRequest{
		Text:  "analyze project",
		Model: &model,
	}); err != nil || st != http.StatusOK {
		t.Fatalf("initial startPrompt = (%d, %v)", st, err)
	}
	for deadline := time.Now().Add(3 * time.Second); svc.isSessionBusy(info.ID) && time.Now().Before(deadline); {
		time.Sleep(15 * time.Millisecond)
	}

	// Retry same model via ContinueTask: must clear poisoned signature, preserve Step 1 read, and NOT duplicate user turn.
	if st, err := svc.startPrompt(context.Background(), info.ID, repoDir, PromptRequest{
		Text:         "analyze project",
		ContinueTask: true,
		Model:        &model,
	}); err != nil || st != http.StatusOK {
		t.Fatalf("retry startPrompt = (%d, %v)", st, err)
	}
	for deadline := time.Now().Add(3 * time.Second); svc.isSessionBusy(info.ID) && time.Now().Before(deadline); {
		time.Sleep(15 * time.Millisecond)
	}

	if sawPoisonedSigOnRetry.Load() {
		t.Fatal("expected poisoned thinking signature to be stripped from SessionRecord on retry")
	}
	if !sawPartialTextOnRetry.Load() {
		t.Fatal("expected partial assistant text to be kept in retry history")
	}
	if !sawCompletedReadOnRetry.Load() || step1ReadRuns.Load() != 1 {
		t.Fatalf("expected Step 1 read tool result to be reused without re-running (runs=%d, seen=%v)", step1ReadRuns.Load(), sawCompletedReadOnRetry.Load())
	}

	rec, ok := svc.store.Get(info.ID)
	if !ok {
		t.Fatal("missing session record")
	}
	userTurnCount := 0
	for _, turn := range rec.Turns {
		if turn.Info.Role == "user" {
			userTurnCount++
		}
		if turn.Info.Error != nil {
			t.Fatalf("expected error to be cleared on resumed partial assistant turn, got %+v", turn.Info.Error)
		}
	}
	if userTurnCount != 1 {
		t.Fatalf("expected exactly 1 user turn without retry duplication, got %d", userTurnCount)
	}
}

func TestPrepareFailedTurnRetryRefusesUnknownMutatingOutcome(t *testing.T) {
	// Mutating turns with an unknown outcome must not be resumed in place, even if the error is recoverable.
	mutRec := SessionRecord{
		ID:      "ses_mut_refuse",
		Runtime: string(RuntimeNative),
		Turns: []MessageTurn{
			{
				Info:  MessageInfo{ID: "u_mut", Role: "user"},
				Parts: []MessagePart{{ID: "p_u", Type: "text", Text: "update config"}},
			},
			{
				Info: MessageInfo{
					ID:   "a_mut",
					Role: "assistant",
					Error: &MessageError{
						Name: "StreamInterruptedError",
						Data: &MessageErrorData{Message: missingResponsesReasoningItem, Kind: ToolOutcomeUnknown},
					},
				},
				Parts: []MessagePart{{
					ID: "p_w", Type: "tool", Tool: "write", CallID: "c_w",
					State: &ToolState{Status: "completed", Input: map[string]any{"filePath": "a.txt"}},
				}},
			},
		},
	}
	resUser, clrAsst := prepareFailedTurnRetryLocked(&mutRec, true, true, true, "update config")
	if resUser != nil || clrAsst != nil || mutRec.Turns[1].Info.Error == nil {
		t.Fatalf("expected mutating/outcome_unknown turn to refuse in-place retry rewrite: resUser=%v clrAsst=%v err=%+v", resUser, clrAsst, mutRec.Turns[1].Info.Error)
	}
}

func TestRunnerThinkingSignatureErrorRecognizesOnlyMissingResponsesReasoningItems(t *testing.T) {
	for _, tt := range []struct {
		name string
		msg  string
		want bool
	}{
		{"relay error", missingResponsesReasoningItem, true},
		{"structured error", `{"error":{"message":"Item with id 'rs_test456' not found."}}`, true},
		{"missing model", "HTTP 404: The model was not found", false},
		{"missing tool call", strings.ReplaceAll(missingResponsesReasoningItem, "rs_test123", "fc_test123"), false},
		{"unrelated not found", "HTTP 404: Item with id 'rs_test123' was processed. The model was not found.", false},
		{"empty reasoning id", "HTTP 404: Item with id 'rs_' not found.", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := isThinkingSignatureErrorText(tt.msg); got != tt.want {
				t.Errorf("isThinkingSignatureErrorText(%q) = %v; want %v", tt.msg, got, tt.want)
			}
		})
	}
}

func TestNativeSteerConfigPropagation(t *testing.T) {
	repoDir := initTestGitRepo(t)
	stateRoot := t.TempDir()
	storeDir := filepath.Join(stateRoot, "sessions")
	t.Setenv("HOME", stateRoot)

	wtMgr := worktree.NewManager(repoDir)
	svc := NewService(repoDir, wtMgr, statusbar.NewTracker(), storeDir)
	defer svc.CloseAll()

	started := make(chan struct{}, 1)
	var gotMode, gotProv, gotModel, gotEffort string

	svc.SetNativeEngine(&scriptedNativeEngine{
		runFn: func(ctx context.Context, req NativeTurnRequest) error {
			select {
			case started <- struct{}{}:
			default:
			}
			select {
			case <-req.SteerNotify():
			case <-time.After(3 * time.Second):
				t.Errorf("timed out waiting for steer notification")
				return nil
			}
			items := req.SteerDrainItems()
			if len(items) != 1 {
				t.Errorf("expected 1 steer item, got %d", len(items))
			}
			gotMode, gotProv, gotModel, gotEffort = req.SteerTakeConfig()
			m2, p2, md2, e2 := req.SteerTakeConfig()
			if m2 != "" || p2 != "" || md2 != "" || e2 != "" {
				t.Errorf("expected second SteerTakeConfig to be empty, got %q/%q/%q/%q", m2, p2, md2, e2)
			}
			req.Emit(NativeEvent{Kind: NativeEventTextStart, Step: 2, PartID: "txt_cfg"})
			req.Emit(NativeEvent{Kind: NativeEventTextDelta, Step: 2, PartID: "txt_cfg", Text: "Switched!"})
			req.Emit(NativeEvent{Kind: NativeEventTextEnd, Step: 2, PartID: "txt_cfg", Text: "Switched!"})
			req.Emit(NativeEvent{Kind: NativeEventTurnFinish, Step: 2, Finish: "stop"})
			return nil
		},
	})

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	info := createSandboxSession(t, svc, string(RuntimeNative), repoDir, "local")

	initBody := `{"text":"plan first","agent":"plan","model":{"providerID":"openai","modelID":"model-a"},"variant":"low"}`
	r1 := httptest.NewRecorder()
	mux.ServeHTTP(r1, httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async", strings.NewReader(initBody)))
	if r1.Code != http.StatusOK {
		t.Fatalf("initial prompt = %d %s", r1.Code, r1.Body.String())
	}

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for turn start")
	}

	steerBody := `{"text":"now build with model-b","agent":"build","model":{"providerID":"anthropic","modelID":"claude-sonnet"},"variant":"high"}`
	rSteer := httptest.NewRecorder()
	mux.ServeHTTP(rSteer, httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async", strings.NewReader(steerBody)))
	if rSteer.Code != http.StatusOK {
		t.Fatalf("steer prompt = %d %s", rSteer.Code, rSteer.Body.String())
	}

	for deadline := time.Now().Add(4 * time.Second); svc.isSessionBusy(info.ID) && time.Now().Before(deadline); {
		time.Sleep(15 * time.Millisecond)
	}

	if gotMode != "build" || gotProv != "anthropic" || gotModel != "claude-sonnet" || gotEffort != "high" {
		t.Fatalf("SteerTakeConfig() = (%q, %q, %q, %q), want (build, anthropic, claude-sonnet, high)", gotMode, gotProv, gotModel, gotEffort)
	}

	rec, ok := svc.store.Get(info.ID)
	if !ok {
		t.Fatalf("session %s not found", info.ID)
	}
	var lastAsst *MessageTurn
	for i := len(rec.Turns) - 1; i >= 0; i-- {
		if rec.Turns[i].Info.Role == "assistant" {
			lastAsst = &rec.Turns[i]
			break
		}
	}
	if lastAsst == nil {
		t.Fatalf("expected assistant turn")
	}
	if lastAsst.Info.Mode != "build" || lastAsst.Info.ProviderID != "anthropic" || lastAsst.Info.ModelID != "claude-sonnet" {
		t.Fatalf("expected steered assistant turn metadata (build, anthropic, claude-sonnet), got (%q, %q, %q)",
			lastAsst.Info.Mode, lastAsst.Info.ProviderID, lastAsst.Info.ModelID)
	}
}

func TestNativeLateSteerBeforeFinishContinuesWithoutDropping(t *testing.T) {
	t.Run("success", func(t *testing.T) { testNativeLateSteerBeforeFinish(t, nil, "stop") })
	t.Run("terminal empty reply", func(t *testing.T) { testNativeLateSteerBeforeFinish(t, nonReplayableNativeError{}, "tool-calls") })
}

func testNativeLateSteerBeforeFinish(t *testing.T, firstErr error, firstFinish string) {
	t.Helper()
	repoDir := initTestGitRepo(t)
	stateRoot := t.TempDir()
	storeDir := filepath.Join(stateRoot, "sessions")
	t.Setenv("HOME", stateRoot)

	wtMgr := worktree.NewManager(repoDir)
	svc := NewService(repoDir, wtMgr, statusbar.NewTracker(), storeDir)
	defer svc.CloseAll()

	firstStarted := make(chan struct{}, 1)
	releaseFirst := make(chan struct{})
	var mu sync.Mutex
	var calls []NativeTurnRequest

	svc.SetNativeEngine(&scriptedNativeEngine{
		runFn: func(ctx context.Context, req NativeTurnRequest) error {
			mu.Lock()
			callIdx := len(calls) + 1
			calls = append(calls, req)
			mu.Unlock()
			if callIdx == 1 {
				select {
				case firstStarted <- struct{}{}:
				default:
				}
				select {
				case <-releaseFirst:
				case <-ctx.Done():
					return ctx.Err()
				}
				// Simulate engine returning right after its final step without
				// draining a steer that arrived in the tail window. Both RunTurn calls
				// intentionally emit the same raw PartID ("txt_1") just like hoxi-agent's
				// per-RunTurn partSeq counter does.
				req.Emit(NativeEvent{Kind: NativeEventTextStart, Step: 1, PartID: "txt_1"})
				req.Emit(NativeEvent{Kind: NativeEventTextDelta, Step: 1, PartID: "txt_1", Text: "First turn done."})
				req.Emit(NativeEvent{Kind: NativeEventTextEnd, Step: 1, PartID: "txt_1", Text: "First turn done."})
				if firstErr != nil {
					return firstErr
				}
				req.Emit(NativeEvent{Kind: NativeEventTurnFinish, Step: 1, Finish: "stop"})
				return nil
			}
			req.Emit(NativeEvent{Kind: NativeEventTextStart, Step: 1, PartID: "txt_1"})
			req.Emit(NativeEvent{Kind: NativeEventTextDelta, Step: 1, PartID: "txt_1", Text: "Late steer handled."})
			req.Emit(NativeEvent{Kind: NativeEventTextEnd, Step: 1, PartID: "txt_1", Text: "Late steer handled."})
			req.Emit(NativeEvent{Kind: NativeEventTurnFinish, Step: 1, Finish: "stop"})
			return nil
		},
	})

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	info := createSandboxSession(t, svc, string(RuntimeNative), repoDir, "local")
	initResp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async",
		`{"text":"initial work","agent":"plan","model":{"providerID":"openai","modelID":"model-a"},"variant":"low"}`)
	if initResp.Code != http.StatusOK {
		t.Fatalf("init prompt = %d %s", initResp.Code, initResp.Body.String())
	}
	select {
	case <-firstStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first turn")
	}

	steerResp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async",
		`{"text":"do follow-up now","agent":"build","model":{"providerID":"anthropic","modelID":"claude-sonnet"},"variant":"high"}`)
	if steerResp.Code != http.StatusOK {
		t.Fatalf("late steer prompt = %d %s", steerResp.Code, steerResp.Body.String())
	}

	close(releaseFirst)
	for dl := time.Now().Add(4 * time.Second); svc.isSessionBusy(info.ID) && time.Now().Before(dl); {
		time.Sleep(15 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 2 {
		t.Fatalf("expected late steer to trigger 2nd RunTurn call instead of dropping, got %d calls", len(calls))
	}
	second := calls[1]
	if !strings.Contains(second.UserPrompt, "do follow-up now") {
		t.Fatalf("expected 2nd RunTurn prompt to carry late steer text, got %q", second.UserPrompt)
	}
	if second.Mode != "build" || second.ProviderID != "anthropic" || second.ModelID != "claude-sonnet" || second.Effort != "high" {
		t.Fatalf("expected 2nd RunTurn config updated to build/anthropic/claude-sonnet/high, got %s/%s/%s/%s",
			second.Mode, second.ProviderID, second.ModelID, second.Effort)
	}
	foundFirstReply := false
	for _, msg := range second.History {
		for _, blk := range msg.Content {
			if msg.Role == "assistant" && strings.Contains(blk.Text, "First turn done.") {
				foundFirstReply = true
			}
		}
	}
	if !foundFirstReply {
		t.Fatalf("expected 2nd RunTurn history to include completed first assistant reply, got %+v", second.History)
	}
	if pending := svc.pendingSteerSessions(); len(pending) != 0 {
		t.Fatalf("expected no pending steers after finish, got %v", pending)
	}

	// Verify both assistant turns exist in the persisted store with distinct part IDs,
	// preserved text, and accurate finish reasons (no PartID collision overwrite).
	rec, ok := svc.store.Get(info.ID)
	if !ok {
		t.Fatalf("expected session %s in store", info.ID)
	}
	var asstTurns []MessageTurn
	for _, turn := range rec.Turns {
		if turn.Info.Role == "assistant" {
			asstTurns = append(asstTurns, turn)
		}
	}
	if len(asstTurns) != 2 {
		t.Fatalf("expected 2 persisted assistant turns, got %d (%+v)", len(asstTurns), asstTurns)
	}
	if asstTurns[0].Info.Finish != firstFinish || asstTurns[1].Info.Finish != "stop" {
		t.Fatalf("expected assistant finish reasons (%q, stop), got (%q, %q)",
			firstFinish, asstTurns[0].Info.Finish, asstTurns[1].Info.Finish)
	}
	if len(asstTurns[0].Parts) == 0 || asstTurns[0].Parts[0].Text != "First turn done." {
		t.Fatalf("expected first assistant turn to preserve 'First turn done.', got %+v", asstTurns[0].Parts)
	}
	if len(asstTurns[1].Parts) == 0 || asstTurns[1].Parts[0].Text != "Late steer handled." {
		t.Fatalf("expected second assistant turn to contain 'Late steer handled.', got %+v", asstTurns[1].Parts)
	}
	if asstTurns[0].Parts[0].ID == asstTurns[1].Parts[0].ID {
		t.Fatalf("expected distinct persisted part IDs across continuation runs, both were %q", asstTurns[0].Parts[0].ID)
	}
}

func TestNativeSteerQueueTryCloseWaitsForInflightPushAndBlocksAfterClose(t *testing.T) {
	t.Parallel()
	q := &nativeSteerQueue{}
	if !q.BeginPush() {
		t.Fatal("BeginPush on open queue must succeed")
	}

	closeRes := make(chan bool, 1)
	go func() {
		closeRes <- q.TryCloseForFinish(context.Background())
	}()

	select {
	case got := <-closeRes:
		t.Fatalf("TryCloseForFinish returned %v while push was still in flight", got)
	case <-time.After(40 * time.Millisecond):
	}

	if !q.CommitPush(NativeSteerItem{UserMsgID: "msg_u_inflight", Prompt: "late"}) {
		t.Fatal("CommitPush must succeed before queue closes")
	}
	if closed := <-closeRes; closed {
		t.Fatal("TryCloseForFinish must return false when committed steer item is pending")
	}
	if q.IsClosed() {
		t.Fatal("queue must stay open while pending steer has not been drained")
	}

	if drained := q.DrainItems(); len(drained) != 1 || drained[0].UserMsgID != "msg_u_inflight" {
		t.Fatalf("unexpected drained items: %+v", drained)
	}
	if !q.TryCloseForFinish(context.Background()) {
		t.Fatal("TryCloseForFinish must return true once empty with no in-flight pushes")
	}
	if !q.IsClosed() {
		t.Fatal("queue must report closed after TryCloseForFinish succeeds")
	}
	if q.BeginPush() {
		t.Fatal("BeginPush must return false after queue is closed")
	}
	if q.Push("ignored") {
		t.Fatal("Push on closed queue must return false")
	}
	if q.PushItem(NativeSteerItem{UserMsgID: "msg_u_after_close", Prompt: "ignored"}) {
		t.Fatal("PushItem on closed queue must return false")
	}
	if q.HasPending() {
		t.Fatal("PushItem on closed queue must not enqueue items")
	}
}
