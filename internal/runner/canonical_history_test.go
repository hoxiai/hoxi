package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/attachment"
	"github.com/hoxiai/hoxi/internal/llm"
	"github.com/hoxiai/hoxi/internal/runner/memstore"
)

func TestCanonicalHistoryAffinityAndOrphanToolRepair(t *testing.T) {
	root := t.TempDir()
	svc := NewService(root, nil, nil, filepath.Join(root, "sessions.json"))

	turns := []MessageTurn{
		{
			Info: MessageInfo{ID: "msg_u1", Role: "user"},
			Parts: []MessagePart{
				{ID: "p_u1", Type: "text", Text: "Refactor main.go"},
			},
		},
		{
			Info: MessageInfo{
				ID:         "msg_a1",
				Role:       "assistant",
				ProviderID: "anthropic",
				ModelID:    "claude-sonnet-4-5",
			},
			Parts: []MessagePart{
				{
					ID:   "p_think_1",
					Type: "reasoning",
					Text: "Checking imports first",
					Metadata: map[string]interface{}{
						"providerID": "anthropic",
						"modelID":    "claude-sonnet-4-5",
						"signature":  "sig_claude_123",
					},
				},
				{ID: "p_txt_1", Type: "text", Text: "Inspecting workspace..."},
				// 1) Completed read-only tool -> paired normally
				{
					ID:     "p_t_ok",
					Type:   "tool",
					Tool:   "read",
					CallID: "call_ok",
					State: &ToolState{
						Status:   "completed",
						Input:    map[string]interface{}{"filePath": "main.go"},
						Output:   "package main",
						Metadata: map[string]interface{}{"thoughtSignature": "gem_sig_ignore_diff_model"},
					},
				},
				// 2) Unstarted pending tool from interrupted batch -> stripped cleanly so no 400!
				{
					ID:     "p_t_pending",
					Type:   "tool",
					Tool:   "grep",
					CallID: "call_pending",
					State: &ToolState{
						Status: "pending",
						Input:  map[string]interface{}{"pattern": "TODO"},
					},
				},
				// 3) Running read-only tool from crash -> stripped cleanly
				{
					ID:     "p_t_ro_run",
					Type:   "tool",
					Tool:   "glob",
					CallID: "call_ro_run",
					State: &ToolState{
						Status: "running",
						Input:  map[string]interface{}{"pattern": "*.go"},
					},
				},
				// 4) Running mutating tool from crash -> paired with synthetic [outcome_unknown] error result!
				{
					ID:     "p_t_mut_run",
					Type:   "tool",
					Tool:   "bash",
					CallID: "call_mut_run",
					State: &ToolState{
						Status: "running",
						Input:  map[string]interface{}{"command": "go generate ./..."},
					},
				},
			},
		},
	}

	// Case A: Same provider + model -> replays private thinking + signature, repairs orphan tools!
	sameMsgs := svc.projectCanonicalNativeHistory(svc.rootDir, turns, "anthropic", "claude-sonnet-4-5")
	if len(sameMsgs) != 3 {
		t.Fatalf("expected 3 projected messages (user, assistant, user tool_results), got %d", len(sameMsgs))
	}
	asst := sameMsgs[1].Content
	if len(asst) != 4 {
		t.Fatalf("expected thinking + text + 2 valid tool_use blocks (pending & running read-only stripped), got %d: %+v", len(asst), asst)
	}
	if asst[0].Type != "thinking" || asst[0].Signature != "sig_claude_123" {
		t.Fatalf("expected thinking block with signature on same-model replay, got: %+v", asst[0])
	}
	results := sameMsgs[2].Content
	if len(results) != 2 {
		t.Fatalf("expected 1-to-1 paired tool_results (len=2), got %d: %+v", len(results), results)
	}
	if results[0].ToolUseID != "call_ok" || results[0].IsError {
		t.Fatalf("unexpected completed tool_result: %+v", results[0])
	}
	if results[1].ToolUseID != "call_mut_run" || !results[1].IsError || !strings.Contains(results[1].Text, "[outcome_unknown]") {
		t.Fatalf("expected [outcome_unknown] synthesized tool_result for running mutating bash, got: %+v", results[1])
	}

	// Case B: Switched model mid-session (e.g. anthropic -> openai/gpt-5) -> strips private thinking & signatures!
	switchedMsgs := svc.projectCanonicalNativeHistory(svc.rootDir, turns, "openai", "gpt-5")
	for _, b := range switchedMsgs[1].Content {
		if b.Type == "thinking" {
			t.Fatalf("expected private thinking block to be stripped on cross-model switch, got: %+v", b)
		}
		if b.Signature != "" {
			t.Fatalf("expected provider-specific signature to be stripped on cross-model switch, got: %+v", b)
		}
	}
}

type interruptedNativeEngine struct {
	mutateBeforeDrop bool
}

func (e *interruptedNativeEngine) RunTurn(_ context.Context, req NativeTurnRequest) error {
	if req.Emit != nil {
		req.Emit(NativeEvent{
			Kind:      NativeEventThinkingEnd,
			PartID:    "prt_think_1",
			Text:      "Planning step",
			Signature: "sig_abc",
		})
		if e.mutateBeforeDrop {
			req.Emit(NativeEvent{
				Kind:     NativeEventToolRunning,
				PartID:   "prt_bash_1",
				CallID:   "call_bash_1",
				ToolName: "bash",
				Input:    map[string]any{"command": "touch mutated.txt"},
			})
		} else {
			req.Emit(NativeEvent{
				Kind:     NativeEventToolPending,
				PartID:   "prt_read_1",
				CallID:   "call_read_1",
				ToolName: "read",
				Input:    map[string]any{"filePath": "README.md"},
			})
		}
	}
	return errors.New("unexpected EOF: model stream ended before terminal frame")
}

func (e *interruptedNativeEngine) Summarize(_ context.Context, _, _, _ string) (string, error) {
	return "", nil
}

func waitForRunnerSessionIdle(t *testing.T, ch <-chan SSEEvent) {
	t.Helper()
	deadline := time.After(runTestTurnTimeout())
	for {
		select {
		case evt := <-ch:
			if evt.Type == "session.status" {
				if st, ok := evt.Properties["status"].(SessionStatus); ok && st.Type == "idle" {
					return
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for session idle")
		}
	}
}

func TestNativeTurnSettlementDistinguishesStreamInterruptAndOutcomeUnknown(t *testing.T) {
	root := t.TempDir()
	ws := filepath.Join(root, "ws")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	svc := NewService(ws, nil, nil, filepath.Join(root, "sessions.json"))
	defer svc.CloseAll()

	// 1) Stream drops BEFORE any mutating tool ran -> Finish="interrupted", IsRetryable=true, pending read settled as "cancelled"
	recRO := SessionRecord{
		ID:           "ses_nat_ro_drop",
		Runtime:      string(RuntimeNative),
		ProviderID:   "anthropic",
		ModelID:      "claude-sonnet-4-5",
		ProjectDir:   ws,
		WorktreePath: ws,
	}
	if err := svc.store.Put(recRO); err != nil {
		t.Fatal(err)
	}
	svc.SetNativeEngine(&interruptedNativeEngine{mutateBeforeDrop: false})
	chRO, unsubRO := svc.Subscribe(recRO.ID)
	defer unsubRO()
	u1 := MessageInfo{ID: "msg_u_ro", SessionID: recRO.ID, Role: "user", Time: MessageTime{Created: time.Now().UnixMilli()}}
	p1 := []MessagePart{{ID: "prt_u_ro", SessionID: recRO.ID, MessageID: u1.ID, Type: "text", Text: "inspect"}}
	if err := svc.startNativeTurn(recRO, "code", "claude-sonnet-4-5", "", "", "inspect", u1, p1, "msg_a_ro"); err != nil {
		t.Fatal(err)
	}
	waitForRunnerSessionIdle(t, chRO)

	gotRO, ok := svc.store.Get(recRO.ID)
	if !ok || len(gotRO.Turns) != 2 {
		t.Fatalf("expected 2 turns, got: %+v", gotRO.Turns)
	}
	asstRO := gotRO.Turns[1]
	if asstRO.Info.Finish != TurnFinishInterrupted {
		t.Fatalf("expected Finish=%q on truncated stream, got %q", TurnFinishInterrupted, asstRO.Info.Finish)
	}
	if asstRO.Info.Error == nil || asstRO.Info.Error.Data == nil || !asstRO.Info.Error.Data.IsRetryable {
		t.Fatalf("expected read-only interrupted turn to be retryable, got: %+v", asstRO.Info.Error)
	}
	// Verify lossless signature was persisted on reasoning part!
	if sig := stringMetaField(asstRO.Parts[0].Metadata, "signature"); sig != "sig_abc" {
		t.Fatalf("expected persisted reasoning signature 'sig_abc', got %q", sig)
	}

	// 2) Stream drops WHILE mutating bash tool was running -> Finish="interrupted", Kind="outcome_unknown", IsRetryable=false!
	svc2 := NewService(ws, nil, nil, filepath.Join(root, "sessions2.json"))
	defer svc2.CloseAll()
	recMut := SessionRecord{
		ID:           "ses_nat_mut_drop",
		Runtime:      string(RuntimeNative),
		ProviderID:   "openai",
		ModelID:      "gpt-5",
		ProjectDir:   ws,
		WorktreePath: ws,
	}
	if err := svc2.store.Put(recMut); err != nil {
		t.Fatal(err)
	}
	svc2.SetNativeEngine(&interruptedNativeEngine{mutateBeforeDrop: true})
	chMut, unsubMut := svc2.Subscribe(recMut.ID)
	defer unsubMut()
	u2 := MessageInfo{ID: "msg_u_mut", SessionID: recMut.ID, Role: "user", Time: MessageTime{Created: time.Now().UnixMilli()}}
	p2 := []MessagePart{{ID: "prt_u_mut", SessionID: recMut.ID, MessageID: u2.ID, Type: "text", Text: "deploy"}}
	if err := svc2.startNativeTurn(recMut, "code", "gpt-5", "", "", "deploy", u2, p2, "msg_a_mut"); err != nil {
		t.Fatal(err)
	}
	waitForRunnerSessionIdle(t, chMut)

	gotMut, ok := svc2.store.Get(recMut.ID)
	if !ok || len(gotMut.Turns) != 2 {
		t.Fatalf("expected 2 turns, got: %+v", gotMut.Turns)
	}
	asstMut := gotMut.Turns[1]
	if asstMut.Info.Finish != TurnFinishInterrupted {
		t.Fatalf("expected Finish=%q, got %q", TurnFinishInterrupted, asstMut.Info.Finish)
	}
	if asstMut.Info.Error == nil || asstMut.Info.Error.Data == nil || asstMut.Info.Error.Data.IsRetryable {
		t.Fatalf("expected IsRetryable=false when mutating tool has unknown outcome, got: %+v", asstMut.Info.Error)
	}
	if asstMut.Info.Error.Data.Kind != ToolOutcomeUnknown {
		t.Fatalf("expected Error.Data.Kind=%q, got %q", ToolOutcomeUnknown, asstMut.Info.Error.Data.Kind)
	}
	var bashTool *MessagePart
	for i := range asstMut.Parts {
		if asstMut.Parts[i].Type == "tool" {
			bashTool = &asstMut.Parts[i]
		}
	}
	if bashTool == nil || stringMetaField(bashTool.State.Metadata, "outcome") != ToolOutcomeUnknown {
		t.Fatalf("expected settled bash tool Metadata[outcome]=%q, got: %+v", ToolOutcomeUnknown, bashTool)
	}
}

func TestClassifyRelayRustlsDisconnectAndSkipDiscardedReasoning(t *testing.T) {
	root := t.TempDir()
	ws := filepath.Join(root, "ws")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	svc := NewService(ws, nil, nil, filepath.Join(root, "sessions.json"))
	defer svc.CloseAll()

	rec := SessionRecord{
		ID:           "ses_rustls_classify",
		Runtime:      string(RuntimeNative),
		ProviderID:   "subapi",
		ModelID:      "openai-codex-gpt-6.2-sol",
		ProjectDir:   ws,
		WorktreePath: ws,
		Turns: []MessageTurn{
			{
				Info:  MessageInfo{ID: "msg_u1", SessionID: "ses_rustls_classify", Role: "user"},
				Parts: []MessagePart{{ID: "p_u1", Type: "text", Text: "check"}},
			},
			{
				Info: MessageInfo{
					ID:         "msg_a1",
					SessionID:  "ses_rustls_classify",
					Role:       "assistant",
					ProviderID: "subapi",
					ModelID:    "openai-codex-gpt-6.2-sol",
				},
				Parts: []MessagePart{
					{
						ID:   "p_th_discarded",
						Type: "reasoning",
						Text: "aborted thought",
						Metadata: map[string]interface{}{
							"providerID":           "subapi",
							"modelID":              "openai-codex-gpt-6.2-sol",
							"signature":            "enc_old",
							"discarded":            true,
							"signatureInvalidated": true,
						},
					},
					{
						ID:   "p_th_fresh",
						Type: "reasoning",
						Text: "fresh thought",
						Metadata: map[string]interface{}{
							"providerID": "subapi",
							"modelID":    "openai-codex-gpt-6.2-sol",
							"signature":  "enc_fresh",
						},
					},
					{ID: "p_txt", Type: "text", Text: "Done."},
				},
			},
		},
	}
	if err := svc.store.Put(rec); err != nil {
		t.Fatal(err)
	}

	rustlsErr := errors.New(`openai responses stream error: {"code":null,"message":"ChatGPT Codex 流读取中断: error decoding response body → error reading a body from connection → peer closed connection without sending TLS close_notify: https://docs.rs/rustls/latest/rustls/manual/_03_howto/index.html#unexpected-eof","param":null,"sequence_number":887,"type":"error"}`)
	finish, msgErr := svc.classifyNativeTurnFailure(rec.ID, "msg_a1", rustlsErr, nil)
	if finish != TurnFinishInterrupted || msgErr == nil || msgErr.Name != "StreamInterruptedError" {
		t.Fatalf("expected StreamInterruptedError on rustls disconnect, got finish=%q err=%+v", finish, msgErr)
	}
	if msgErr.Data == nil || msgErr.Data.Kind != string(llm.FaultKindNetwork) || !msgErr.Data.IsRetryable {
		t.Fatalf("expected retryable network fault for read-only rustls drop, got: %+v", msgErr.Data)
	}

	// Pre-stream HTTP 502 with similar text stays NativeAgentError so StatusCode/Upstream metadata is preserved.
	preStreamErr := &llm.StreamHTTPError{StatusCode: 502, Message: "peer closed connection"}
	finishHTTP, errHTTP := svc.classifyNativeTurnFailure(rec.ID, "msg_a1", preStreamErr, nil)
	if finishHTTP != "error" || errHTTP == nil || errHTTP.Name != "NativeAgentError" || errHTTP.Data == nil || errHTTP.Data.StatusCode != 502 {
		t.Fatalf("expected pre-stream StreamHTTPError to remain NativeAgentError with status 502, got finish=%q err=%+v", finishHTTP, errHTTP)
	}

	// Canonical history skips discarded reasoning while keeping fresh reasoning.
	msgs := svc.projectCanonicalNativeHistory(ws, rec.Turns, "subapi", "openai-codex-gpt-6.2-sol")
	if len(msgs) != 2 || msgs[1].Role != "assistant" {
		t.Fatalf("unexpected canonical history: %+v", msgs)
	}
	for _, b := range msgs[1].Content {
		if b.Type == "thinking" && (b.Text == "aborted thought" || b.Signature == "enc_old") {
			t.Fatalf("discarded reasoning leaked into canonical history: %+v", b)
		}
	}
	foundFresh := false
	for _, b := range msgs[1].Content {
		if b.Type == "thinking" && b.Text == "fresh thought" && b.Signature == "enc_fresh" {
			foundFresh = true
		}
	}
	if !foundFresh {
		t.Fatalf("expected fresh reasoning to remain in canonical history: %+v", msgs[1].Content)
	}
}

func TestCanonicalHistoryBeforeStepCompactionMatchesLivePrefixLayout(t *testing.T) {
	root := t.TempDir()
	svc := NewService(root, nil, nil, filepath.Join(root, "sessions.json"))

	// Case 1: Mid-turn ("before_step") compaction followed by retained assistant step 2 and step 3.
	// Must NOT inject a synthetic assistant ack before step 2 so msgs[1] matches hoxi-agent's live
	// post-compaction prefix byte-for-byte and preserves warm KV caches across turns.
	turns := []MessageTurn{
		{
			Info:  MessageInfo{ID: "msg_u1", Role: "user"},
			Parts: []MessagePart{{ID: "p_u1", Type: "text", Text: "Audit all repos"}},
		},
		{
			Info: MessageInfo{
				ID:         "msg_a1",
				Role:       "assistant",
				ParentID:   "msg_u1",
				ProviderID: "ainode-pro",
				ModelID:    "gemini-4-neon-xhigh",
			},
			Parts: []MessagePart{
				{
					ID:     "p_t1",
					Type:   "tool",
					Tool:   "read",
					CallID: "call_step1",
					State: &ToolState{
						Status:   "completed",
						Input:    map[string]interface{}{"filePath": "old.go"},
						Output:   "OLD_STEP_1_PAYLOAD",
						Metadata: map[string]interface{}{"step": 1},
					},
				},
				{
					ID:     "p_t2",
					Type:   "tool",
					Tool:   "read",
					CallID: "call_step2",
					State: &ToolState{
						Status:   "completed",
						Input:    map[string]interface{}{"filePath": "kept.go"},
						Output:   "KEPT_STEP_2_PAYLOAD",
						Metadata: map[string]interface{}{"step": 2},
					},
				},
				{
					ID:   "prt_cmp_msg_a1",
					Type: "compaction",
					Text: "## Checkpoint\n- Audited old.go",
					Metadata: map[string]interface{}{
						"scope":        "before_step",
						"keepFromStep": 2,
						"step":         3,
					},
				},
				{
					ID:       "p_txt3",
					Type:     "text",
					Text:     "All checks complete.",
					Metadata: map[string]interface{}{"step": 3},
				},
			},
		},
	}

	projected := svc.projectCanonicalNativeHistory(root, turns, "ainode-pro", "gemini-4-neon-xhigh")
	// Expected exact layout:
	// [0] user: <context_checkpoint>...
	// [1] assistant: tool_use(call_step2)  (NO synthetic "Understood..." block!)
	// [2] user: tool_result(call_step2)
	// [3] assistant: text("All checks complete.")
	if len(projected) != 4 {
		t.Fatalf("expected 4 projected messages, got %d: %+v", len(projected), projected)
	}
	if projected[0].Role != "user" || !strings.Contains(projected[0].Content[0].Text, "<context_checkpoint>") {
		t.Fatalf("unexpected projected[0]: %+v", projected[0])
	}
	if projected[1].Role != "assistant" || len(projected[1].Content) != 1 || projected[1].Content[0].Type != "tool_use" || projected[1].Content[0].ID != "call_step2" {
		t.Fatalf("expected projected[1] to be retained step 2 tool_use without synthetic ack, got: %+v", projected[1])
	}
	if projected[2].Role != "user" || len(projected[2].Content) != 1 || projected[2].Content[0].Type != "tool_result" || projected[2].Content[0].Text != "KEPT_STEP_2_PAYLOAD" {
		t.Fatalf("unexpected projected[2]: %+v", projected[2])
	}
	if projected[3].Role != "assistant" || len(projected[3].Content) != 1 || projected[3].Content[0].Text != "All checks complete." {
		t.Fatalf("unexpected projected[3]: %+v", projected[3])
	}
	for _, m := range projected {
		for _, b := range m.Content {
			if strings.Contains(b.Text, "OLD_STEP_1_PAYLOAD") {
				t.Fatalf("pre-checkpoint step 1 leaked into projected history: %+v", b)
			}
		}
	}

	// Case 2: Mid-turn ("before_step") compaction where no parts were emitted at step >= keepFromStep
	// (e.g. turn aborted immediately after compaction), followed by a new user turn.
	// Must still insert the synthetic assistant ack to preserve strict user/assistant alternation.
	abortedTurns := []MessageTurn{
		{
			Info:  MessageInfo{ID: "msg_u1", Role: "user"},
			Parts: []MessagePart{{ID: "p_u1", Type: "text", Text: "First task"}},
		},
		{
			Info: MessageInfo{ID: "msg_a1", Role: "assistant", ParentID: "msg_u1"},
			Parts: []MessagePart{
				{
					ID:     "p_t1",
					Type:   "tool",
					Tool:   "read",
					CallID: "call_step1",
					State: &ToolState{
						Status:   "completed",
						Input:    map[string]interface{}{"filePath": "old.go"},
						Output:   "OLD_STEP_1",
						Metadata: map[string]interface{}{"step": 1},
					},
				},
				{
					ID:   "prt_cmp_msg_a1",
					Type: "compaction",
					Text: "## Checkpoint\n- Aborted right after compaction",
					Metadata: map[string]interface{}{
						"scope":        "before_step",
						"keepFromStep": 2,
						"step":         2,
					},
				},
			},
		},
		{
			Info:  MessageInfo{ID: "msg_u2", Role: "user"},
			Parts: []MessagePart{{ID: "p_u2", Type: "text", Text: "Continue"}},
		},
	}

	abortedProj := svc.projectCanonicalNativeHistory(root, abortedTurns, "ainode-pro", "gemini-4-neon-xhigh")
	if len(abortedProj) != 3 {
		t.Fatalf("expected 3 messages with synthetic ack before next user turn, got %d: %+v", len(abortedProj), abortedProj)
	}
	if abortedProj[0].Role != "user" || abortedProj[1].Role != "assistant" || abortedProj[2].Role != "user" {
		t.Fatalf("broken role alternation after empty before_step tail: %+v", abortedProj)
	}
	if !strings.Contains(abortedProj[1].Content[0].Text, "Understood. Continuing from the compacted checkpoint.") {
		t.Fatalf("expected synthetic assistant ack when before_step tail starts with user turn, got: %+v", abortedProj[1])
	}
}

func liveNativeTurnMessages(req NativeTurnRequest) []NativeMessage {
	msgs := append([]NativeMessage(nil), req.History...)
	userBlocks := req.UserBlocks
	if len(userBlocks) == 0 {
		userBlocks = []NativeContentBlock{{Type: "text", Text: req.UserPrompt}}
	}
	return append(msgs, NativeMessage{Role: "user", Content: userBlocks})
}

func runTestNativePrompt(t *testing.T, svc *Service, sessionID, ws string, req PromptRequest) {
	t.Helper()
	ch, unsub := svc.Subscribe(sessionID)
	defer unsub()
	status, _, err := svc.startPromptWithReceipt(context.Background(), sessionID, ws, req)
	if err != nil || status != 200 {
		t.Fatalf("startPrompt(%q): status=%d err=%v", req.Text, status, err)
	}
	waitForRunnerSessionIdle(t, ch)
}

func TestNativeTurnConsecutiveUserTurnsMatchReplayedHistory(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	ws := t.TempDir()
	svc := NewService(ws, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	defer svc.CloseAll()

	var mu sync.Mutex
	var reqs []NativeTurnRequest
	svc.SetNativeEngine(&scriptedNativeEngine{
		runFn: func(_ context.Context, req NativeTurnRequest) error {
			mu.Lock()
			reqs = append(reqs, req)
			n := len(reqs)
			mu.Unlock()
			if n == 1 {
				return errors.New("upstream 502 before any assistant output")
			}
			reply := "Reply 2"
			if n != 2 {
				reply = "Reply 3"
			}
			req.Emit(NativeEvent{Kind: NativeEventTextStart, Step: 1, PartID: "txt_1"})
			req.Emit(NativeEvent{Kind: NativeEventTextDelta, Step: 1, PartID: "txt_1", Text: reply})
			req.Emit(NativeEvent{Kind: NativeEventTextEnd, Step: 1, PartID: "txt_1", Text: reply})
			req.Emit(NativeEvent{Kind: NativeEventTurnFinish, Step: 1, Finish: "stop"})
			return nil
		},
	})

	rec := SessionRecord{
		ID: "ses_consec_users", Runtime: string(RuntimeNative),
		ProviderID: "ainode-pro", ModelID: "gemini-4-neon-xhigh",
		ProjectDir: ws, WorktreePath: ws,
	}
	if err := svc.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	if _, _, err := memstore.SaveMemoryDocument(ws, "session", rec.ID, "Keep replies concise"); err != nil {
		t.Fatal(err)
	}
	model := &PromptModel{ProviderID: "ainode-pro", ModelID: "gemini-4-neon-xhigh"}
	for _, text := range []string{"First prompt", "Second prompt", "Third prompt"} {
		runTestNativePrompt(t, svc, rec.ID, ws, PromptRequest{Text: text, Runtime: string(RuntimeNative), Agent: "build", Model: model})
	}

	mu.Lock()
	captured := append([]NativeTurnRequest(nil), reqs...)
	mu.Unlock()
	if len(captured) != 3 {
		t.Fatalf("expected 3 captured turns, got %d", len(captured))
	}
	turn2Live := append(liveNativeTurnMessages(captured[1]), NativeMessage{
		Role: "assistant", Content: []NativeContentBlock{{Type: "text", Text: "Reply 2"}},
	})
	if len(turn2Live) != 2 || turn2Live[0].Role != "user" || len(turn2Live[0].Content) != 3 {
		t.Fatalf("expected Turn 2 live messages to coalesce [memory, First prompt, Second prompt] + assistant, got: %+v", turn2Live)
	}
	if !reflect.DeepEqual(turn2Live, captured[2].History) {
		t.Fatalf("Turn 2 live layout diverged from Turn 3 replayed history:\nturn2Live=%+v\nturn3Hist=%+v", turn2Live, captured[2].History)
	}
}

func TestCanonicalHistoryUnsignedOnlyReasoningTurnParity(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	ws := t.TempDir()
	svc := NewService(ws, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	defer svc.CloseAll()

	var mu sync.Mutex
	var reqs []NativeTurnRequest
	svc.SetNativeEngine(&scriptedNativeEngine{
		runFn: func(_ context.Context, req NativeTurnRequest) error {
			mu.Lock()
			reqs = append(reqs, req)
			n := len(reqs)
			mu.Unlock()
			if n == 1 {
				// Interrupted after emitting unsigned reasoning and an unstarted read tool only.
				req.Emit(NativeEvent{Kind: NativeEventThinkingStart, Step: 1, PartID: "th_1"})
				req.Emit(NativeEvent{Kind: NativeEventThinkingDelta, Step: 1, PartID: "th_1", Text: "Thinking before drop"})
				req.Emit(NativeEvent{Kind: NativeEventThinkingEnd, Step: 1, PartID: "th_1", Text: "Thinking before drop"})
				req.Emit(NativeEvent{Kind: NativeEventToolPending, Step: 1, PartID: "tl_1", CallID: "call_pend", ToolName: "read", Input: map[string]any{"filePath": "a.go"}})
				return errors.New("unexpected EOF: model stream ended before terminal frame")
			}
			req.Emit(NativeEvent{Kind: NativeEventThinkingStart, Step: 1, PartID: "th_ok"})
			req.Emit(NativeEvent{Kind: NativeEventThinkingDelta, Step: 1, PartID: "th_ok", Text: "Checking context"})
			req.Emit(NativeEvent{Kind: NativeEventThinkingEnd, Step: 1, PartID: "th_ok", Text: "Checking context"})
			req.Emit(NativeEvent{Kind: NativeEventTextStart, Step: 1, PartID: "txt_ok"})
			req.Emit(NativeEvent{Kind: NativeEventTextDelta, Step: 1, PartID: "txt_ok", Text: "Recovered reply"})
			req.Emit(NativeEvent{Kind: NativeEventTextEnd, Step: 1, PartID: "txt_ok", Text: "Recovered reply"})
			req.Emit(NativeEvent{Kind: NativeEventTurnFinish, Step: 1, Finish: "stop"})
			return nil
		},
	})

	rec := SessionRecord{
		ID: "ses_unsigned_think_drop", Runtime: string(RuntimeNative),
		ProviderID: "ainode-pro", ModelID: "grok-4.7", ProjectDir: ws, WorktreePath: ws,
	}
	if err := svc.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	model := &PromptModel{ProviderID: "ainode-pro", ModelID: "grok-4.7"}
	for _, text := range []string{"Inspect bug", "Retry with focus", "Verify fix"} {
		runTestNativePrompt(t, svc, rec.ID, ws, PromptRequest{Text: text, Runtime: string(RuntimeNative), Agent: "build", Model: model})
	}

	mu.Lock()
	captured := append([]NativeTurnRequest(nil), reqs...)
	mu.Unlock()
	if len(captured) != 3 {
		t.Fatalf("expected 3 captured turns, got %d", len(captured))
	}
	turn2Live := append(liveNativeTurnMessages(captured[1]), NativeMessage{
		Role: "assistant",
		Content: []NativeContentBlock{
			{Type: "thinking", Text: "Checking context"},
			{Type: "text", Text: "Recovered reply"},
		},
	})
	if len(turn2Live) != 2 || turn2Live[0].Role != "user" || len(turn2Live[0].Content) != 2 {
		t.Fatalf("expected dropped unsigned-only assistant turn to coalesce user turns cleanly, got: %+v", turn2Live)
	}
	if !reflect.DeepEqual(turn2Live, captured[2].History) {
		t.Fatalf("Turn 2 live layout diverged from Turn 3 replayed history:\nturn2Live=%+v\nturn3Hist=%+v", turn2Live, captured[2].History)
	}
}

func TestNativeTurnAttachmentLiveMatchesReplayedCanonicalUserBlocks(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())

	for _, tc := range []struct {
		name      string
		withStore bool
		filePart  MessagePart
		wantMedia bool
	}{
		{"image_with_store", true, MessagePart{Type: "file", Mime: "image/png", Filename: "screen.png", URL: "data:image/png;base64,aGVsbG8="}, true},
		{"text_file_with_store", true, MessagePart{Type: "file", Mime: "text/plain", Filename: "notes.txt", URL: "data:text/plain;base64,aGVsbG8="}, false},
		{"text_file_fallback_empty_mime", false, MessagePart{Type: "file", Filename: "notes.txt", URL: "data:text/plain;base64,aGVsbG8="}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ws := t.TempDir()
			svc := NewService(ws, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
			defer svc.CloseAll()
			if tc.withStore {
				svc.attachments = attachment.NewStore(t.TempDir())
			}
			capEng := &multiTurnCaptureEngine{}
			svc.SetNativeEngine(capEng)
			rec := SessionRecord{
				ID: "ses_att_" + tc.name, Runtime: string(RuntimeNative),
				ProviderID: "openai", ModelID: "gpt-5", ProjectDir: ws, WorktreePath: ws,
			}
			if err := svc.store.Put(rec); err != nil {
				t.Fatal(err)
			}
			model := &PromptModel{ProviderID: "openai", ModelID: "gpt-5"}
			runTestNativePrompt(t, svc, rec.ID, ws, PromptRequest{
				Text: "Review attachment", Parts: []MessagePart{tc.filePart},
				Runtime: string(RuntimeNative), Agent: "build", Model: model,
				System: "Base system.\n\n<hoxi_turn_directive>\nKeep output brief.\n</hoxi_turn_directive>",
			})
			runTestNativePrompt(t, svc, rec.ID, ws, PromptRequest{
				Text: "Follow up", Runtime: string(RuntimeNative), Agent: "build", Model: model, System: "Base system.",
			})

			capEng.mu.Lock()
			reqs := append([]NativeTurnRequest(nil), capEng.reqs...)
			capEng.mu.Unlock()
			if len(reqs) != 2 {
				t.Fatalf("expected 2 captured turns, got %d", len(reqs))
			}
			turn1Live := append(liveNativeTurnMessages(reqs[0]), NativeMessage{
				Role: "assistant", Content: []NativeContentBlock{{Type: "text", Text: "ack"}},
			})
			if !reflect.DeepEqual(turn1Live, reqs[1].History) {
				t.Fatalf("Turn 1 live attachment blocks diverged from Turn 2 replayed history:\nlive=%+v\nreplay=%+v", turn1Live, reqs[1].History)
			}
			hasMedia := false
			for _, b := range reqs[0].UserBlocks {
				if b.Type == "media" {
					hasMedia = true
				}
			}
			if hasMedia != tc.wantMedia {
				t.Fatalf("expected hasMedia=%v, got blocks=%+v", tc.wantMedia, reqs[0].UserBlocks)
			}
		})
	}
}
