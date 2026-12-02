package runner

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/statusbar"
	"github.com/hoxiai/hoxi/internal/worktree"
)

func TestNativeTurnConcurrentModePromotionAndSteerNoRace(t *testing.T) {
	repoDir := initTestGitRepo(t)
	stateRoot := t.TempDir()
	storeDir := filepath.Join(stateRoot, "sessions")
	t.Setenv("HOME", stateRoot)

	wtMgr := worktree.NewManager(repoDir)
	svc := NewService(repoDir, wtMgr, statusbar.NewTracker(), storeDir)
	defer svc.CloseAll()

	started := make(chan struct{}, 1)
	steerQueued := make(chan struct{})

	svc.SetNativeEngine(&scriptedNativeEngine{
		runFn: func(ctx context.Context, req NativeTurnRequest) error {
			started <- struct{}{}
			select {
			case <-steerQueued:
			case <-ctx.Done():
				return ctx.Err()
			}
			var wg sync.WaitGroup
			wg.Add(3)
			go func() {
				defer wg.Done()
				_ = req.SteerDrainItems()
			}()
			go func() {
				defer wg.Done()
				req.Emit(NativeEvent{Kind: "mode_promoted", Text: "build"})
			}()
			go func() {
				defer wg.Done()
				req.Emit(NativeEvent{
					Kind: NativeEventTurnUsage,
					Step: 1,
					Usage: &NativeTokenUsage{
						Input:  100,
						Output: 25,
					},
				})
			}()
			wg.Wait()
			req.Emit(NativeEvent{Kind: NativeEventTextStart, Step: 2, PartID: "txt_done"})
			req.Emit(NativeEvent{Kind: NativeEventTextDelta, Step: 2, PartID: "txt_done", Text: "ok"})
			req.Emit(NativeEvent{Kind: NativeEventTextEnd, Step: 2, PartID: "txt_done", Text: "ok"})
			req.Emit(NativeEvent{Kind: NativeEventTurnFinish, Step: 2, Finish: "stop"})
			return nil
		},
	})

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	info := createSandboxSession(t, svc, string(RuntimeNative), repoDir, "local")

	initResp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async",
		`{"text":"plan first","agent":"plan","model":{"providerID":"openai","modelID":"model-a"}}`)
	if initResp.Code != http.StatusOK {
		t.Fatalf("init prompt = %d %s", initResp.Code, initResp.Body.String())
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for engine start")
	}

	steerResp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async",
		`{"text":"switch model","agent":"build","model":{"providerID":"anthropic","modelID":"model-b"}}`)
	if steerResp.Code != http.StatusOK {
		t.Fatalf("steer prompt = %d %s", steerResp.Code, steerResp.Body.String())
	}
	close(steerQueued)

	for dl := time.Now().Add(4 * time.Second); svc.isSessionBusy(info.ID) && time.Now().Before(dl); {
		time.Sleep(15 * time.Millisecond)
	}
	if svc.isSessionBusy(info.ID) {
		t.Fatal("session remained busy after concurrent mode_promoted and steer drain")
	}
}

func TestNativeEarlySteerPruneEmptyAssistantBroadcastsMessageRemoved(t *testing.T) {
	repoDir := initTestGitRepo(t)
	stateRoot := t.TempDir()
	storeDir := filepath.Join(stateRoot, "sessions")
	t.Setenv("HOME", stateRoot)

	wtMgr := worktree.NewManager(repoDir)
	svc := NewService(repoDir, wtMgr, statusbar.NewTracker(), storeDir)
	defer svc.CloseAll()

	started := make(chan struct{}, 1)
	steerReady := make(chan struct{})
	svc.SetNativeEngine(&scriptedNativeEngine{
		runFn: func(ctx context.Context, req NativeTurnRequest) error {
			started <- struct{}{}
			select {
			case <-steerReady:
			case <-ctx.Done():
				return ctx.Err()
			}
			// Drain steer BEFORE emitting any assistant part or usage -> initial
			// empty assistant turn is pruned and must broadcast message.removed.
			items := req.SteerDrainItems()
			if len(items) != 1 {
				t.Errorf("expected 1 steered item, got %d", len(items))
			}
			req.Emit(NativeEvent{Kind: NativeEventTextStart, Step: 1, PartID: "txt_1"})
			req.Emit(NativeEvent{Kind: NativeEventTextDelta, Step: 1, PartID: "txt_1", Text: "handled steer"})
			req.Emit(NativeEvent{Kind: NativeEventTextEnd, Step: 1, PartID: "txt_1", Text: "handled steer"})
			req.Emit(NativeEvent{Kind: NativeEventTurnFinish, Step: 1, Finish: "stop"})
			return nil
		},
	})

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	info := createSandboxSession(t, svc, string(RuntimeNative), repoDir, "local")
	sseCh, unsub := svc.Subscribe(info.ID)
	defer unsub()

	initResp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async", `{"text":"initial"}`)
	if initResp.Code != http.StatusOK {
		t.Fatalf("init = %d %s", initResp.Code, initResp.Body.String())
	}
	var initialAsstID string
	waitForSSEEvent(t, sseCh, func(evt SSEEvent) bool {
		if evt.Type != "message.updated" {
			return false
		}
		mi, ok := evt.Properties["info"].(MessageInfo)
		if ok && mi.Role == "assistant" {
			initialAsstID = mi.ID
			return true
		}
		return false
	}, "initial assistant message.updated")

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for start")
	}

	steerResp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async", `{"text":"actually do this"}`)
	if steerResp.Code != http.StatusOK {
		t.Fatalf("steer = %d %s", steerResp.Code, steerResp.Body.String())
	}
	close(steerReady)

	waitForSSEEvent(t, sseCh, func(evt SSEEvent) bool {
		return evt.Type == "message.removed" && evt.Properties["messageID"] == initialAsstID
	}, "message.removed for pruned empty assistant turn")

	for dl := time.Now().Add(4 * time.Second); svc.isSessionBusy(info.ID) && time.Now().Before(dl); {
		time.Sleep(15 * time.Millisecond)
	}
	rec, ok := svc.store.Get(info.ID)
	if !ok {
		t.Fatal("session missing after turn")
	}
	for _, turn := range rec.Turns {
		if turn.Info.ID == initialAsstID {
			t.Fatalf("pruned empty assistant turn %s still present in store", initialAsstID)
		}
	}
}

func TestNativeSteerModelSwitchPropagatesToSpawnedSubagent(t *testing.T) {
	repoDir := initTestGitRepo(t)
	stateRoot := t.TempDir()
	storeDir := filepath.Join(stateRoot, "sessions")
	t.Setenv("HOME", stateRoot)

	wtMgr := worktree.NewManager(repoDir)
	svc := NewService(repoDir, wtMgr, statusbar.NewTracker(), storeDir)
	defer svc.CloseAll()

	started := make(chan struct{}, 1)
	steerReady := make(chan struct{})
	svc.SetNativeEngine(&scriptedNativeEngine{
		runFn: func(ctx context.Context, req NativeTurnRequest) error {
			started <- struct{}{}
			select {
			case <-steerReady:
			case <-ctx.Done():
				return ctx.Err()
			}
			_ = req.SteerDrainItems()
			// Spawn subagent without explicit providerID/modelID metadata; it should
			// inherit the live steered provider/model rather than the initial turn model.
			req.Emit(NativeEvent{
				Kind:         NativeEventSubtaskStart,
				ParentCallID: "call_sub_1",
				Title:        "check files",
				Text:         "inspect",
				Metadata:     map[string]any{"subagent_type": "explore"},
			})
			req.Emit(NativeEvent{
				Kind:         NativeEventSubtaskEnd,
				ParentCallID: "call_sub_1",
			})
			req.Emit(NativeEvent{Kind: NativeEventTurnFinish, Step: 1, Finish: "stop"})
			return nil
		},
	})

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	info := createSandboxSession(t, svc, string(RuntimeNative), repoDir, "local")

	initResp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async",
		`{"text":"start","model":{"providerID":"openai","modelID":"model-initial"}}`)
	if initResp.Code != http.StatusOK {
		t.Fatalf("init = %d %s", initResp.Code, initResp.Body.String())
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for start")
	}

	steerResp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async",
		`{"text":"use new model","model":{"providerID":"anthropic","modelID":"model-steered"}}`)
	if steerResp.Code != http.StatusOK {
		t.Fatalf("steer = %d %s", steerResp.Code, steerResp.Body.String())
	}
	close(steerReady)

	for dl := time.Now().Add(4 * time.Second); svc.isSessionBusy(info.ID) && time.Now().Before(dl); {
		time.Sleep(15 * time.Millisecond)
	}

	var child *SessionRecord
	for _, s := range svc.store.List(repoDir) {
		if s.ParentID == info.ID {
			if full, ok := svc.store.Get(s.ID); ok && full.Subagent {
				cp := full
				child = &cp
				break
			}
		}
	}
	if child == nil {
		t.Fatal("expected subagent child session to be created")
	}
	if child.ProviderID != "anthropic" || child.ModelID != "model-steered" {
		t.Fatalf("subagent inherited stale model %s/%s, want anthropic/model-steered", child.ProviderID, child.ModelID)
	}
}

func TestNativeSteerRecallMidQueueRollsBackInheritedModeAndModel(t *testing.T) {
	repoDir := initTestGitRepo(t)
	stateRoot := t.TempDir()
	storeDir := filepath.Join(stateRoot, "sessions")
	t.Setenv("HOME", stateRoot)

	wtMgr := worktree.NewManager(repoDir)
	svc := NewService(repoDir, wtMgr, statusbar.NewTracker(), storeDir)
	defer svc.CloseAll()

	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var drainedMode, drainedProv, drainedModel string
	var drainedItems []NativeSteerItem

	svc.SetNativeEngine(&scriptedNativeEngine{
		runFn: func(ctx context.Context, req NativeTurnRequest) error {
			started <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
			drainedItems = req.SteerDrainItems()
			drainedMode, drainedProv, drainedModel, _ = req.SteerTakeConfig()
			req.Emit(NativeEvent{Kind: NativeEventTurnFinish, Step: 1, Finish: "stop"})
			return nil
		},
	})

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	info := createSandboxSession(t, svc, string(RuntimeNative), repoDir, "local")

	initResp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async",
		`{"text":"init","agent":"plan","model":{"providerID":"openai","modelID":"model-a"}}`)
	if initResp.Code != http.StatusOK {
		t.Fatalf("init = %d %s", initResp.Code, initResp.Body.String())
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for start")
	}

	// S1 overrides mode + model.
	s1Resp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async",
		`{"text":"steer one","agent":"build","model":{"providerID":"anthropic","modelID":"model-b"}}`)
	var s1 PromptReceipt
	_ = json.Unmarshal(s1Resp.Body.Bytes(), &s1)

	// S2 is plain text (no explicit agent or model -> inherits S1 while queued).
	s2Resp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async",
		`{"text":"steer two plain"}`)
	var s2 PromptReceipt
	_ = json.Unmarshal(s2Resp.Body.Bytes(), &s2)

	// S3 overrides mode + model again.
	s3Resp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async",
		`{"text":"steer three","agent":"build","model":{"providerID":"google","modelID":"model-c"}}`)
	var s3 PromptReceipt
	_ = json.Unmarshal(s3Resp.Body.Bytes(), &s3)

	// Recall S1: S3 still explicitly sets build + google/model-c, so store stays on S3,
	// while S2 and S3.PrevLedger must be healed back to plan + openai/model-a.
	rec1 := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/recall-steer", `{"messageID":"`+s1.MessageID+`"}`)
	if rec1.Code != http.StatusOK {
		t.Fatalf("recall S1 = %d %s", rec1.Code, rec1.Body.String())
	}
	if recMid, _ := svc.store.Get(info.ID); recMid.Mode != "build" || recMid.ProviderID != "google" || recMid.ModelID != "model-c" {
		t.Fatalf("expected S3 explicit override preserved, got %s/%s/%s", recMid.Mode, recMid.ProviderID, recMid.ModelID)
	}

	// Now recall S3 (tail): only S2 (plain) remains, so session metadata AND ledger
	// must roll back to plan + openai/model-a (NOT S1's recalled build + anthropic/model-b).
	rec3 := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/recall-steer", `{"messageID":"`+s3.MessageID+`"}`)
	if rec3.Code != http.StatusOK {
		t.Fatalf("recall S3 = %d %s", rec3.Code, rec3.Body.String())
	}
	recAfter, _ := svc.store.Get(info.ID)
	if recAfter.Mode != "plan" || recAfter.ProviderID != "openai" || recAfter.ModelID != "model-a" {
		t.Fatalf("expected rollback to plan/openai/model-a with only plain S2 left, got %s/%s/%s", recAfter.Mode, recAfter.ProviderID, recAfter.ModelID)
	}
	if entry, ok := svc.ledger.GetEntry(info.ID); !ok || entry.UserMsgID != s2.MessageID || entry.Mode != "plan" || entry.ProviderID != "openai" || entry.ModelID != "model-a" {
		t.Fatalf("expected ledger on S2 with healed plan/openai/model-a, got ok=%v entry=%+v", ok, entry)
	}

	// Release turn and verify S2 drains with plan/openai/model-a.
	close(release)
	for dl := time.Now().Add(4 * time.Second); svc.isSessionBusy(info.ID) && time.Now().Before(dl); {
		time.Sleep(15 * time.Millisecond)
	}
	if len(drainedItems) != 1 || drainedItems[0].UserMsgID != s2.MessageID {
		t.Fatalf("expected only S2 drained, got %+v", drainedItems)
	}
	if drainedMode != "plan" || drainedProv != "openai" || drainedModel != "model-a" {
		t.Fatalf("S2 leaked recalled S1 config: got %s/%s/%s, want plan/openai/model-a", drainedMode, drainedProv, drainedModel)
	}

	// Also verify direct 2-item case: S1 (override) -> S2 (plain) -> recall S1 directly rolls back store & ledger.
	started2 := make(chan struct{}, 1)
	release2 := make(chan struct{})
	svc.SetNativeEngine(&scriptedNativeEngine{
		runFn: func(ctx context.Context, req NativeTurnRequest) error {
			started2 <- struct{}{}
			select {
			case <-release2:
			case <-ctx.Done():
				return ctx.Err()
			}
			_ = req.SteerDrainItems()
			drainedMode, drainedProv, drainedModel, _ = req.SteerTakeConfig()
			req.Emit(NativeEvent{Kind: NativeEventTurnFinish, Step: 1, Finish: "stop"})
			return nil
		},
	})
	init2 := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async",
		`{"text":"init2","agent":"plan","model":{"providerID":"openai","modelID":"model-a"}}`)
	if init2.Code != http.StatusOK {
		t.Fatalf("init2 = %d %s", init2.Code, init2.Body.String())
	}
	select {
	case <-started2:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for second start")
	}
	sA := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async",
		`{"text":"override","agent":"build","model":{"providerID":"anthropic","modelID":"model-b"}}`)
	var rA PromptReceipt
	_ = json.Unmarshal(sA.Body.Bytes(), &rA)
	sB := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async", `{"text":"plain follow up"}`)
	var rB PromptReceipt
	_ = json.Unmarshal(sB.Body.Bytes(), &rB)

	recA := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/recall-steer", `{"messageID":"`+rA.MessageID+`"}`)
	if recA.Code != http.StatusOK {
		t.Fatalf("recall sA = %d %s", recA.Code, recA.Body.String())
	}
	rec2After, _ := svc.store.Get(info.ID)
	if rec2After.Mode != "plan" || rec2After.ProviderID != "openai" || rec2After.ModelID != "model-a" {
		t.Fatalf("direct mid-queue recall leaked S1 into store: got %s/%s/%s", rec2After.Mode, rec2After.ProviderID, rec2After.ModelID)
	}
	if entry, ok := svc.ledger.GetEntry(info.ID); !ok || entry.UserMsgID != rB.MessageID || entry.Mode != "plan" || entry.ProviderID != "openai" || entry.ModelID != "model-a" {
		t.Fatalf("direct mid-queue recall leaked S1 into ledger: ok=%v entry=%+v", ok, entry)
	}
	close(release2)
	for dl := time.Now().Add(4 * time.Second); svc.isSessionBusy(info.ID) && time.Now().Before(dl); {
		time.Sleep(15 * time.Millisecond)
	}
	if drainedMode != "plan" || drainedProv != "openai" || drainedModel != "model-a" {
		t.Fatalf("direct mid-queue recall leaked S1 into drained S2: got %s/%s/%s", drainedMode, drainedProv, drainedModel)
	}
}

func TestMaterializeNativeHandoffAndPromptRuntimeForCodex(t *testing.T) {
	repoDir := initTestGitRepo(t)
	stateRoot := t.TempDir()
	storeDir := filepath.Join(stateRoot, "sessions")
	t.Setenv("HOME", stateRoot)

	wtMgr := worktree.NewManager(repoDir)
	svc := NewService(repoDir, wtMgr, statusbar.NewTracker(), storeDir)
	defer svc.CloseAll()

	codexRes, err := svc.MaterializeNativeHandoff(NativeHandoffRequest{
		TargetDirectory: repoDir,
		Title:           "Codex CLI Handoff",
		ProviderID:      "codex",
		ModelID:         "gpt-5-codex",
	})
	if err != nil {
		t.Fatalf("MaterializeNativeHandoff(codex) error: %v", err)
	}
	codexID, _ := codexRes["id"].(string)
	if !strings.HasPrefix(codexID, "ses_cdx_") {
		t.Fatalf("expected Codex CLI handoff session ID prefix ses_cdx_, got %q", codexID)
	}
	codexRec, ok := svc.store.Get(codexID)
	if !ok || codexRec.Runtime != string(RuntimeCodex) {
		t.Fatalf("expected Codex CLI handoff Runtime=codex, got ok=%v runtime=%q", ok, codexRec.Runtime)
	}

	directRes, err := svc.MaterializeNativeHandoff(NativeHandoffRequest{
		TargetDirectory: repoDir,
		Title:           "Codex Direct Handoff",
		ProviderID:      "openai",
		ModelID:         "gpt-5-codex",
	})
	if err != nil {
		t.Fatalf("MaterializeNativeHandoff(openai) error: %v", err)
	}
	directID, _ := directRes["id"].(string)
	if !strings.HasPrefix(directID, "ses_nat_") {
		t.Fatalf("expected Codex Direct handoff session ID prefix ses_nat_, got %q", directID)
	}
	directRec, ok := svc.store.Get(directID)
	if !ok || directRec.Runtime != string(RuntimeNative) {
		t.Fatalf("expected Codex Direct handoff Runtime=native, got ok=%v runtime=%q", ok, directRec.Runtime)
	}

	// Legacy already-imported session with Runtime=native + ProviderID=codex must
	// automatically route to RuntimeCodex when no explicit provider overrides it
	// (including model-only requests where ProviderID is omitted).
	if got := resolveRequestedPromptRuntime(PromptRequest{Text: "continue"}, string(RuntimeNative), "codex"); got != string(RuntimeCodex) {
		t.Fatalf("legacy native+codex prompt runtime = %q, want %q", got, RuntimeCodex)
	}
	if got := resolveRequestedPromptRuntime(PromptRequest{
		Text:  "continue with model only",
		Model: &PromptModel{ModelID: "gpt-5-codex"},
	}, string(RuntimeNative), "codex"); got != string(RuntimeCodex) {
		t.Fatalf("legacy native+codex model-only prompt runtime = %q, want %q", got, RuntimeCodex)
	}
	// Explicit native provider switch in the request must still stay on RuntimeNative.
	if got := resolveRequestedPromptRuntime(PromptRequest{
		Text:  "switch to openai",
		Model: &PromptModel{ProviderID: "openai", ModelID: "gpt-5"},
	}, string(RuntimeNative), "codex"); got != string(RuntimeNative) {
		t.Fatalf("explicit openai model switch runtime = %q, want %q", got, RuntimeNative)
	}
}
