package runner

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/runner/memstore"
	"github.com/hoxiai/hoxi/internal/statusbar"
	"github.com/hoxiai/hoxi/internal/worktree"
)

func liveNativeTurnMessagesCanonical(req NativeTurnRequest) []NativeMessage {
	msgs := append([]NativeMessage(nil), req.History...)
	userBlocks := req.UserBlocks
	if len(userBlocks) == 0 {
		userBlocks = []NativeContentBlock{{Type: "text", Text: req.UserPrompt}}
	}
	return appendCanonicalMessage(msgs, "user", userBlocks)
}

func TestNativeRestartResumeUnstartedUserTurnPreservesByteIdenticalPrefix(t *testing.T) {
	repoDir := initTestGitRepo(t)
	stateRoot := t.TempDir()
	storeDir := filepath.Join(stateRoot, "sessions")
	t.Setenv("HOME", stateRoot)
	t.Setenv("HOXI_HOME", stateRoot)

	var mu sync.Mutex
	var reqs []NativeTurnRequest
	turn2Started := make(chan struct{})

	wtMgr1 := worktree.NewManager(repoDir)
	svc1 := NewService(repoDir, wtMgr1, statusbar.NewTracker(), storeDir)
	svc1.SetNativeEngine(&scriptedNativeEngine{
		runFn: func(ctx context.Context, req NativeTurnRequest) error {
			mu.Lock()
			reqs = append(reqs, req)
			call := len(reqs)
			mu.Unlock()
			if call == 1 {
				req.Emit(NativeEvent{Kind: NativeEventTextStart, Step: 1, PartID: "txt_1"})
				req.Emit(NativeEvent{Kind: NativeEventTextDelta, Step: 1, PartID: "txt_1", Text: "v1.2.33 deployed."})
				req.Emit(NativeEvent{Kind: NativeEventTextEnd, Step: 1, PartID: "txt_1", Text: "v1.2.33 deployed."})
				req.Emit(NativeEvent{Kind: NativeEventTurnFinish, Step: 1, Finish: "stop"})
				return nil
			}
			// Turn 2 hangs before emitting any part or usage until Hoxi restarts.
			close(turn2Started)
			<-ctx.Done()
			return ctx.Err()
		},
	})

	info := createSandboxSession(t, svc1, string(RuntimeNative), repoDir, "local")
	model := &PromptModel{ProviderID: "ainode-pro", ModelID: "gpt-6.3-astra"}

	// Turn 1 completes and populates automatic session memory on disk.
	runTestNativePrompt(t, svc1, info.ID, repoDir, PromptRequest{
		Text:    "Deploy Service",
		Runtime: string(RuntimeNative),
		Agent:   "build",
		Model:   model,
	})

	// Turn 2 is submitted, then interrupted by a graceful restart before any output arrives.
	if status, err := svc1.startPrompt(context.Background(), info.ID, repoDir, PromptRequest{
		Text:            "Did the work app publish a new version?",
		Runtime:         string(RuntimeNative),
		Agent:           "build",
		Model:           model,
		ClientRequestID: "req-unstarted-restart",
	}); err != nil || status != http.StatusOK {
		t.Fatalf("startPrompt turn 2 = (%d, %v)", status, err)
	}
	select {
	case <-turn2Started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for turn 2 to enter native engine")
	}

	svc1.PrepareForRestart(context.Background())

	wtMgr2 := worktree.NewManager(repoDir)
	svc2 := NewService(repoDir, wtMgr2, statusbar.NewTracker(), storeDir)
	defer svc2.CloseAll()

	svc2.SetNativeEngine(&scriptedNativeEngine{
		runFn: func(_ context.Context, req NativeTurnRequest) error {
			mu.Lock()
			reqs = append(reqs, req)
			call := len(reqs)
			mu.Unlock()
			reply := "Not yet published."
			if call > 3 {
				reply = "Publishing now."
			}
			req.Emit(NativeEvent{Kind: NativeEventTextStart, Step: 1, PartID: "txt_res"})
			req.Emit(NativeEvent{Kind: NativeEventTextDelta, Step: 1, PartID: "txt_res", Text: reply})
			req.Emit(NativeEvent{Kind: NativeEventTextEnd, Step: 1, PartID: "txt_res", Text: reply})
			req.Emit(NativeEvent{Kind: NativeEventTurnFinish, Step: 1, Finish: "stop"})
			return nil
		},
	})

	svc2.ResumeInterruptedTurns(context.Background())
	for deadline := time.Now().Add(4 * time.Second); svc2.isSessionBusy(info.ID) && time.Now().Before(deadline); {
		time.Sleep(15 * time.Millisecond)
	}
	if svc2.isSessionBusy(info.ID) {
		t.Fatal("resumed unstarted turn did not finish")
	}

	// Turn 3 follows up immediately after the resumed turn finishes.
	runTestNativePrompt(t, svc2, info.ID, repoDir, PromptRequest{
		Text:    "Okay, please publish it",
		Runtime: string(RuntimeNative),
		Agent:   "build",
		Model:   model,
	})

	mu.Lock()
	captured := append([]NativeTurnRequest(nil), reqs...)
	mu.Unlock()
	if len(captured) != 4 {
		t.Fatalf("expected 4 native calls (turn1, interrupted turn2, resumed turn2, turn3), got %d", len(captured))
	}

	origTurn2Live := liveNativeTurnMessagesCanonical(captured[1])
	resumedTurn2Live := liveNativeTurnMessagesCanonical(captured[2])
	if !reflect.DeepEqual(origTurn2Live, resumedTurn2Live) {
		t.Fatalf("resumed unstarted turn diverged from original live request:\norig=%+v\nresumed=%+v", origTurn2Live, resumedTurn2Live)
	}
	for _, b := range captured[2].UserBlocks {
		if strings.Contains(b.Text, "Hoxi restarted while your previous turn") || strings.Contains(b.Text, "<session_handoff_memory>") {
			t.Fatalf("unstarted pending user turn must not receive synthetic restart/handoff text, got: %+v", captured[2].UserBlocks)
		}
	}

	expectedTurn3Hist := append(resumedTurn2Live, NativeMessage{
		Role:    "assistant",
		Content: []NativeContentBlock{{Type: "text", Text: "Not yet published."}},
	})
	if !reflect.DeepEqual(expectedTurn3Hist, captured[3].History) {
		t.Fatalf("Turn 3 replayed history diverged from resumed Turn 2 live messages:\nwant=%+v\ngot=%+v", expectedTurn3Hist, captured[3].History)
	}
}

func TestNativeRestartResumeAfterPartialToolsPreservesCanonicalPrefixParity(t *testing.T) {
	repoDir := initTestGitRepo(t)
	stateRoot := t.TempDir()
	storeDir := filepath.Join(stateRoot, "sessions")
	t.Setenv("HOME", stateRoot)
	t.Setenv("HOXI_HOME", stateRoot)

	var mu sync.Mutex
	var reqs []NativeTurnRequest
	step1Done := make(chan struct{})

	wtMgr1 := worktree.NewManager(repoDir)
	svc1 := NewService(repoDir, wtMgr1, statusbar.NewTracker(), storeDir)
	svc1.SetNativeEngine(&scriptedNativeEngine{
		runFn: func(ctx context.Context, req NativeTurnRequest) error {
			mu.Lock()
			reqs = append(reqs, req)
			mu.Unlock()
			req.Emit(NativeEvent{
				Kind: NativeEventToolCompleted, Step: 1, PartID: "prt_r1", CallID: "call_r1",
				ToolName: "read", Title: "main.go",
				Input: map[string]any{"filePath": "main.go"},
				Text:  "package main",
			})
			close(step1Done)
			<-ctx.Done()
			return ctx.Err()
		},
	})

	info := createSandboxSession(t, svc1, string(RuntimeNative), repoDir, "local")
	if _, _, err := memstore.SaveMemoryDocument(repoDir, "session", info.ID, "Remember production safety checklist"); err != nil {
		t.Fatal(err)
	}
	model := &PromptModel{ProviderID: "ainode-pro", ModelID: "gpt-6.3-astra"}

	if status, err := svc1.startPrompt(context.Background(), info.ID, repoDir, PromptRequest{
		Text:            "Audit and finish implementation",
		Runtime:         string(RuntimeNative),
		Agent:           "build",
		Model:           model,
		ClientRequestID: "req-partial-restart",
	}); err != nil || status != http.StatusOK {
		t.Fatalf("startPrompt = (%d, %v)", status, err)
	}
	select {
	case <-step1Done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for step 1 tool completion")
	}

	svc1.PrepareForRestart(context.Background())

	wtMgr2 := worktree.NewManager(repoDir)
	svc2 := NewService(repoDir, wtMgr2, statusbar.NewTracker(), storeDir)
	defer svc2.CloseAll()

	svc2.SetNativeEngine(&scriptedNativeEngine{
		runFn: func(_ context.Context, req NativeTurnRequest) error {
			mu.Lock()
			reqs = append(reqs, req)
			call := len(reqs)
			mu.Unlock()
			if call == 2 {
				req.Emit(NativeEvent{
					Kind: NativeEventToolCompleted, Step: 1, PartID: "prt_r2", CallID: "call_r2",
					ToolName: "glob", Title: "*.go",
					Input: map[string]any{"pattern": "*.go"},
					Text:  "main.go",
				})
				req.Emit(NativeEvent{Kind: NativeEventTextStart, Step: 2, PartID: "txt_2"})
				req.Emit(NativeEvent{Kind: NativeEventTextDelta, Step: 2, PartID: "txt_2", Text: "Completed after restart."})
				req.Emit(NativeEvent{Kind: NativeEventTextEnd, Step: 2, PartID: "txt_2", Text: "Completed after restart."})
				req.Emit(NativeEvent{Kind: NativeEventTurnFinish, Step: 2, Finish: "stop"})
				return nil
			}
			req.Emit(NativeEvent{Kind: NativeEventTextStart, Step: 1, PartID: "txt_3"})
			req.Emit(NativeEvent{Kind: NativeEventTextDelta, Step: 1, PartID: "txt_3", Text: "Committed."})
			req.Emit(NativeEvent{Kind: NativeEventTextEnd, Step: 1, PartID: "txt_3", Text: "Committed."})
			req.Emit(NativeEvent{Kind: NativeEventTurnFinish, Step: 1, Finish: "stop"})
			return nil
		},
	})

	svc2.ResumeInterruptedTurns(context.Background())
	for deadline := time.Now().Add(4 * time.Second); svc2.isSessionBusy(info.ID) && time.Now().Before(deadline); {
		time.Sleep(15 * time.Millisecond)
	}
	if svc2.isSessionBusy(info.ID) {
		t.Fatal("resumed partial turn did not finish")
	}

	// Next user turn must see the exact synthetic resume prompt persisted in canonical replay.
	runTestNativePrompt(t, svc2, info.ID, repoDir, PromptRequest{
		Text:    "Commit changes",
		Runtime: string(RuntimeNative),
		Agent:   "build",
		Model:   model,
	})

	mu.Lock()
	captured := append([]NativeTurnRequest(nil), reqs...)
	mu.Unlock()
	if len(captured) != 3 {
		t.Fatalf("expected 3 native calls, got %d", len(captured))
	}

	// Reconstruct the exact live messages at the end of the resumed turn (call 2).
	resumedEndLive := liveNativeTurnMessagesCanonical(captured[1])
	resumedEndLive = appendCanonicalMessage(resumedEndLive, "assistant", []NativeContentBlock{{
		Type:  "tool_use",
		ID:    "call_r2",
		Name:  "glob",
		Input: json.RawMessage(`{"pattern":"*.go"}`),
	}})
	resumedEndLive = appendCanonicalMessage(resumedEndLive, "user", []NativeContentBlock{{
		Type:      "tool_result",
		ToolUseID: "call_r2",
		Text:      "main.go",
	}})
	resumedEndLive = appendCanonicalMessage(resumedEndLive, "assistant", []NativeContentBlock{{
		Type: "text",
		Text: "Completed after restart.",
	}})

	if !reflect.DeepEqual(resumedEndLive, captured[2].History) {
		t.Fatalf("next turn history diverged from resumed partial turn live layout:\nwant=%+v\ngot=%+v", resumedEndLive, captured[2].History)
	}

	// Verify persisted JSON round-trip preserves parity AND does not add any extra visible user turn.
	rec, ok := svc2.Store().Get(info.ID)
	if !ok {
		t.Fatal("missing session record")
	}
	userTurns := 0
	for _, turn := range rec.Turns {
		if turn.Info.Role == "user" {
			userTurns++
		}
	}
	if userTurns != 2 {
		t.Fatalf("expected exactly 2 visible user turns (no fake restart user bubble), got %d", userTurns)
	}
	raw, err := json.Marshal(rec.Turns[:len(rec.Turns)-2])
	if err != nil {
		t.Fatal(err)
	}
	var roundTripped []MessageTurn
	if err := json.Unmarshal(raw, &roundTripped); err != nil {
		t.Fatal(err)
	}
	reloadedRec := rec
	reloadedRec.Turns = roundTripped
	replayed := svc2.prepareNativeLaunchInput(reloadedRec, nativeLaunchNew, "gpt-6.3-astra", "", "Commit changes", nil, nil).history
	if !reflect.DeepEqual(resumedEndLive, replayed) {
		t.Fatalf("JSON round-tripped canonical replay diverged:\nwant=%+v\ngot=%+v", resumedEndLive, replayed)
	}
}

func TestNativeContinueTaskPartialRetryPreservesCanonicalPrefixParity(t *testing.T) {
	ws := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("HOXI_HOME", t.TempDir())
	svc := NewService(ws, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	defer svc.CloseAll()

	var mu sync.Mutex
	var reqs []NativeTurnRequest
	svc.SetNativeEngine(&scriptedNativeEngine{
		runFn: func(_ context.Context, req NativeTurnRequest) error {
			mu.Lock()
			reqs = append(reqs, req)
			call := len(reqs)
			mu.Unlock()
			switch call {
			case 1:
				req.Emit(NativeEvent{
					Kind: NativeEventToolCompleted, Step: 1, PartID: "prt_1", CallID: "call_read_1",
					ToolName: "read", Title: "a.go",
					Input: map[string]any{"filePath": "a.go"},
					Text:  "package a",
				})
				return errors.New("upstream 503 service unavailable")
			case 2:
				req.Emit(NativeEvent{Kind: NativeEventTextStart, Step: 1, PartID: "txt_2"})
				req.Emit(NativeEvent{Kind: NativeEventTextDelta, Step: 1, PartID: "txt_2", Text: "Recovered analysis."})
				req.Emit(NativeEvent{Kind: NativeEventTextEnd, Step: 1, PartID: "txt_2", Text: "Recovered analysis."})
				req.Emit(NativeEvent{Kind: NativeEventTurnFinish, Step: 1, Finish: "stop"})
				return nil
			default:
				req.Emit(NativeEvent{Kind: NativeEventTextStart, Step: 1, PartID: "txt_3"})
				req.Emit(NativeEvent{Kind: NativeEventTextDelta, Step: 1, PartID: "txt_3", Text: "Done."})
				req.Emit(NativeEvent{Kind: NativeEventTextEnd, Step: 1, PartID: "txt_3", Text: "Done."})
				req.Emit(NativeEvent{Kind: NativeEventTurnFinish, Step: 1, Finish: "stop"})
				return nil
			}
		},
	})

	rec := SessionRecord{
		ID: "ses_continue_parity", Runtime: string(RuntimeNative),
		ProviderID: "ainode-pro", ModelID: "gpt-6.3-astra",
		ProjectDir: ws, WorktreePath: ws,
	}
	if err := svc.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	model := &PromptModel{ProviderID: "ainode-pro", ModelID: "gpt-6.3-astra"}

	runTestNativePrompt(t, svc, rec.ID, ws, PromptRequest{Text: "Inspect a.go", Runtime: string(RuntimeNative), Agent: "build", Model: model})
	runTestNativePrompt(t, svc, rec.ID, ws, PromptRequest{Text: "Inspect a.go", ContinueTask: true, Runtime: string(RuntimeNative), Agent: "build", Model: model})
	runTestNativePrompt(t, svc, rec.ID, ws, PromptRequest{Text: "Follow up", Runtime: string(RuntimeNative), Agent: "build", Model: model})

	mu.Lock()
	captured := append([]NativeTurnRequest(nil), reqs...)
	mu.Unlock()
	if len(captured) != 3 {
		t.Fatalf("expected 3 calls, got %d", len(captured))
	}
	retryEndLive := append(liveNativeTurnMessagesCanonical(captured[1]), NativeMessage{
		Role:    "assistant",
		Content: []NativeContentBlock{{Type: "text", Text: "Recovered analysis."}},
	})
	if !reflect.DeepEqual(retryEndLive, captured[2].History) {
		t.Fatalf("follow-up history diverged from ContinueTask partial retry live layout:\nwant=%+v\ngot=%+v", retryEndLive, captured[2].History)
	}
}

func TestNativeResumeContextEdgeCases(t *testing.T) {
	root := t.TempDir()
	svc := NewService(root, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	defer svc.CloseAll()

	// 1. Mid-turn before_step compaction past step 1 must NOT replay pre-step-1 resume_context.
	compactedTurns := []MessageTurn{
		{
			Info:  MessageInfo{ID: "msg_u1", Role: "user"},
			Parts: []MessagePart{{ID: "p_u1", Type: "text", Text: "Initial"}},
		},
		{
			Info: MessageInfo{ID: "msg_a2", Role: "assistant", ProviderID: "ainode-pro", ModelID: "gpt-6.3-astra"},
			Parts: []MessagePart{
				buildNativeResumeContextPart("ses_x", "msg_a2", []string{"Synthetic resume prompt"}),
				{ID: "p_s1", Type: "text", Text: "Step 1", Metadata: map[string]interface{}{"step": 1}},
				{
					ID: "prt_cmp_msg_a2", Type: "compaction", Text: "Summary of step 1",
					Metadata: map[string]interface{}{"scope": "before_step", "keepFromStep": 2, "step": 2},
				},
				{ID: "p_s2", Type: "text", Text: "Step 2 reply", Metadata: map[string]interface{}{"step": 2}},
			},
		},
	}
	proj := svc.projectCanonicalNativeHistory(root, compactedTurns, "ainode-pro", "gpt-6.3-astra")
	for _, m := range proj {
		for _, b := range m.Content {
			if strings.Contains(b.Text, "Synthetic resume prompt") {
				t.Fatalf("before_step compaction with keepFromStep=2 must skip pre-step-1 resume_context, got %+v", proj)
			}
		}
	}

	// 2. A resumed assistant turn that produced only unsigned reasoning (unreplayable) must not emit orphaned resume_context.
	unsignedOnlyTurns := []MessageTurn{
		{
			Info:  MessageInfo{ID: "msg_u1", Role: "user"},
			Parts: []MessagePart{{ID: "p_u1", Type: "text", Text: "Initial"}},
		},
		{
			Info: MessageInfo{ID: "msg_a1", Role: "assistant", ProviderID: "ainode-pro", ModelID: "gpt-6.3-astra"},
			Parts: []MessagePart{
				buildNativeResumeContextPart("ses_x", "msg_a1", []string{"Orphaned resume prompt"}),
				{ID: "p_think", Type: "reasoning", Text: "unsigned thought"},
			},
		},
	}
	proj2 := svc.projectCanonicalNativeHistory(root, unsignedOnlyTurns, "ainode-pro", "gpt-6.3-astra")
	if len(proj2) != 1 || proj2[0].Role != "user" || len(proj2[0].Content) != 1 || proj2[0].Content[0].Text != "Initial" {
		t.Fatalf("unreplayable resumed assistant turn must not leak orphaned resume_context, got %+v", proj2)
	}
}
