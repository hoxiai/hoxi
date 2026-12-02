package runner

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/runner/sessionstore"
	"github.com/hoxiai/hoxi/internal/statusbar"
	"github.com/hoxiai/hoxi/internal/worktree"
)

func postRunnerJSON(mux *http.ServeMux, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)
	return rec
}

func waitForSSEEvent(t *testing.T, ch <-chan SSEEvent, match func(SSEEvent) bool, desc string) SSEEvent {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case evt := <-ch:
			if match(evt) {
				return evt
			}
		case <-deadline:
			t.Fatalf("timed out waiting for SSE event: %s", desc)
		}
	}
}

func TestNativeSteerRecallBeforeDrainRollsBackStateAndEmitsSSE(t *testing.T) {
	repoDir := initTestGitRepo(t)
	stateRoot := t.TempDir()
	storeDir := filepath.Join(stateRoot, "sessions")
	t.Setenv("HOME", stateRoot)

	wtMgr := worktree.NewManager(repoDir)
	svc := NewService(repoDir, wtMgr, statusbar.NewTracker(), storeDir)
	defer svc.CloseAll()

	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var drainedItems []NativeSteerItem
	var gotMode, gotProv, gotModel, gotEffort string

	svc.SetNativeEngine(&scriptedNativeEngine{
		runFn: func(ctx context.Context, req NativeTurnRequest) error {
			select {
			case started <- struct{}{}:
			default:
			}
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
			drainedItems = req.SteerDrainItems()
			gotMode, gotProv, gotModel, gotEffort = req.SteerTakeConfig()
			req.Emit(NativeEvent{Kind: NativeEventTextStart, Step: 1, PartID: "txt_1"})
			req.Emit(NativeEvent{Kind: NativeEventTextDelta, Step: 1, PartID: "txt_1", Text: "Done original."})
			req.Emit(NativeEvent{Kind: NativeEventTextEnd, Step: 1, PartID: "txt_1", Text: "Done original."})
			req.Emit(NativeEvent{Kind: NativeEventTurnFinish, Step: 1, Finish: "stop"})
			return nil
		},
	})

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	info := createSandboxSession(t, svc, string(RuntimeNative), repoDir, "local")
	sseCh, unsub := svc.Subscribe(info.ID)
	defer unsub()

	initResp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async",
		`{"text":"original plan task","agent":"plan","model":{"providerID":"openai","modelID":"model-a"},"variant":"low"}`)
	if initResp.Code != http.StatusOK {
		t.Fatalf("initial prompt = %d %s", initResp.Code, initResp.Body.String())
	}
	var initReceipt PromptReceipt
	if err := json.Unmarshal(initResp.Body.Bytes(), &initReceipt); err != nil {
		t.Fatalf("decode init receipt: %v", err)
	}

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for engine start")
	}

	svc.SetSkillResolver(func(_ context.Context, _, _ string, sel SkillSelection) (ResolvedSkill, error) {
		return ResolvedSkill{Name: sel.Name, Content: "Demo skill body"}, nil
	})
	// Register a skill override so we also verify recall clears userSkillByMsg.
	steerBody := `{"text":"switch to build now","agent":"build","model":{"providerID":"anthropic","modelID":"claude-sonnet"},"variant":"high","skillSelection":{"key":"skl_demo","name":"demo-skill"}}`
	steerResp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async", steerBody)
	if steerResp.Code != http.StatusOK {
		t.Fatalf("steer prompt = %d %s", steerResp.Code, steerResp.Body.String())
	}
	var steerReceipt PromptReceipt
	if err := json.Unmarshal(steerResp.Body.Bytes(), &steerReceipt); err != nil {
		t.Fatalf("decode steer receipt: %v", err)
	}
	if steerReceipt.MessageID == "" {
		t.Fatal("expected steer MessageID")
	}

	// Verify pending SSE event and status snapshot include the pending steer ID.
	waitForSSEEvent(t, sseCh, func(evt SSEEvent) bool {
		if evt.Type != "session.steer.updated" {
			return false
		}
		ids, _ := evt.Properties["messageIDs"].([]string)
		return len(ids) == 1 && ids[0] == steerReceipt.MessageID
	}, "session.steer.updated with steerMsgID")

	snap := svc.statusSnapshotFrameAt(1)
	if !strings.Contains(snap, `"pendingSteer":{"`+info.ID+`":["`+steerReceipt.MessageID+`"]}`) {
		t.Fatalf("expected status snapshot to contain pendingSteer for %s, got: %s", info.ID, snap)
	}

	// Verify skill override and updated store/ledger state before recall.
	if _, ok := svc.userSkillByMsg.Load(steerReceipt.MessageID); !ok {
		t.Fatalf("expected userSkillByMsg entry for %s", steerReceipt.MessageID)
	}
	if recBefore, ok := svc.store.Get(info.ID); !ok || recBefore.Mode != "build" || recBefore.ModelID != "claude-sonnet" {
		t.Fatalf("expected pre-recall metadata updated to build/claude-sonnet, got %+v", recBefore)
	}
	if entry, ok := svc.ledger.GetEntry(info.ID); !ok || entry.UserMsgID != steerReceipt.MessageID {
		t.Fatalf("expected ledger updated to steer msg %s, got ok=%v entry=%+v", steerReceipt.MessageID, ok, entry)
	}

	// Recall the pending steer before engine drains it.
	recallResp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/recall-steer",
		`{"messageID":"`+steerReceipt.MessageID+`"}`)
	if recallResp.Code != http.StatusOK {
		t.Fatalf("recall-steer = %d %s", recallResp.Code, recallResp.Body.String())
	}
	var recallBody struct {
		OK                bool     `json:"ok"`
		Recalled          bool     `json:"recalled"`
		MessageID         string   `json:"messageID"`
		PendingMessageIDs []string `json:"pendingMessageIDs"`
	}
	if err := json.Unmarshal(recallResp.Body.Bytes(), &recallBody); err != nil {
		t.Fatalf("decode recall body: %v", err)
	}
	if !recallBody.OK || !recallBody.Recalled || recallBody.MessageID != steerReceipt.MessageID || len(recallBody.PendingMessageIDs) != 0 {
		t.Fatalf("unexpected recall response: %+v", recallBody)
	}

	// Verify SSE events: message.removed, session.steer.updated([]), and session.updated (rolled back).
	var sawRemoved, sawSteerCleared, sawSessionUpdated bool
	deadline := time.After(3 * time.Second)
	for !(sawRemoved && sawSteerCleared && sawSessionUpdated) {
		select {
		case evt := <-sseCh:
			switch evt.Type {
			case "message.removed":
				if evt.Properties["messageID"] == steerReceipt.MessageID {
					sawRemoved = true
				}
			case "session.steer.updated":
				if ids, ok := evt.Properties["messageIDs"].([]string); ok && len(ids) == 0 {
					sawSteerCleared = true
				}
			case "session.updated":
				if si, ok := evt.Properties["info"].(SessionInfo); ok && si.Mode == "plan" && si.ModelID == "model-a" && si.ProviderID == "openai" {
					sawSessionUpdated = true
				}
			}
		case <-deadline:
			t.Fatalf("missing SSE events after recall: removed=%v cleared=%v updated=%v", sawRemoved, sawSteerCleared, sawSessionUpdated)
		}
	}

	// Verify store, snapshots, skill map, ledger, and status snapshot rolled back cleanly.
	if _, ok := svc.userSkillByMsg.Load(steerReceipt.MessageID); ok {
		t.Fatal("expected userSkillByMsg entry to be deleted after recall")
	}
	recAfter, ok := svc.store.Get(info.ID)
	if !ok {
		t.Fatalf("session %s missing after recall", info.ID)
	}
	if recAfter.Mode != "plan" || recAfter.ProviderID != "openai" || recAfter.ModelID != "model-a" {
		t.Fatalf("expected metadata rolled back to plan/openai/model-a, got %s/%s/%s", recAfter.Mode, recAfter.ProviderID, recAfter.ModelID)
	}
	for _, turn := range recAfter.Turns {
		if turn.Info.ID == steerReceipt.MessageID {
			t.Fatalf("expected recalled turn %s removed from rec.Turns", steerReceipt.MessageID)
		}
	}
	if _, hasSnap := recAfter.Snapshots[steerReceipt.MessageID]; hasSnap {
		t.Fatalf("expected snapshot for %s removed", steerReceipt.MessageID)
	}
	if entry, ok := svc.ledger.GetEntry(info.ID); !ok || entry.UserMsgID != initReceipt.MessageID || entry.Mode != "plan" {
		t.Fatalf("expected ledger rolled back to initial msg %s/plan, got ok=%v entry=%+v", initReceipt.MessageID, ok, entry)
	}
	if snapAfter := svc.statusSnapshotFrameAt(2); !strings.Contains(snapAfter, `"pendingSteer":{}`) {
		t.Fatalf("expected empty pendingSteer in status snapshot after recall, got: %s", snapAfter)
	}

	// Verify transcript rewrite persists cleanly on disk reload.
	reloadedStore := sessionstore.NewStore(storeDir)
	reloadedRec, ok := reloadedStore.Get(info.ID)
	if !ok {
		t.Fatalf("session %s missing after store reload", info.ID)
	}
	for _, turn := range reloadedRec.Turns {
		if turn.Info.ID == steerReceipt.MessageID {
			t.Fatalf("recalled steer turn %s reappeared after disk reload", steerReceipt.MessageID)
		}
	}

	// Release original turn and confirm engine never sees the recalled steer or its config.
	close(release)
	for dl := time.Now().Add(4 * time.Second); svc.isSessionBusy(info.ID) && time.Now().Before(dl); {
		time.Sleep(15 * time.Millisecond)
	}
	if len(drainedItems) != 0 {
		t.Fatalf("expected 0 drained steer items after recall, got %d", len(drainedItems))
	}
	if gotMode != "" || gotProv != "" || gotModel != "" || gotEffort != "" {
		t.Fatalf("expected empty SteerTakeConfig after recall, got (%q,%q,%q,%q)", gotMode, gotProv, gotModel, gotEffort)
	}
	if _, stillInflight := svc.ledger.GetEntry(info.ID); stillInflight {
		t.Fatal("expected inflight ledger entry cleared after original turn completed")
	}
}

func TestNativeSteerRecallMultiSteerMiddleAndTailSplicing(t *testing.T) {
	repoDir := initTestGitRepo(t)
	stateRoot := t.TempDir()
	storeDir := filepath.Join(stateRoot, "sessions")
	t.Setenv("HOME", stateRoot)

	wtMgr := worktree.NewManager(repoDir)
	svc := NewService(repoDir, wtMgr, statusbar.NewTracker(), storeDir)
	defer svc.CloseAll()

	started := make(chan struct{}, 1)
	release := make(chan struct{})
	svc.SetNativeEngine(&scriptedNativeEngine{
		runFn: func(ctx context.Context, req NativeTurnRequest) error {
			select {
			case started <- struct{}{}:
			default:
			}
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
			req.Emit(NativeEvent{Kind: NativeEventTurnFinish, Step: 1, Finish: "stop"})
			return nil
		},
	})
	defer close(release)

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	info := createSandboxSession(t, svc, string(RuntimeNative), repoDir, "local")

	initResp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async",
		`{"text":"init","agent":"plan","model":{"providerID":"openai","modelID":"model-a"}}`)
	var initR PromptReceipt
	_ = json.Unmarshal(initResp.Body.Bytes(), &initR)

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for start")
	}

	s1Resp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async",
		`{"text":"steer one","agent":"build","model":{"providerID":"anthropic","modelID":"model-b"}}`)
	var s1 PromptReceipt
	_ = json.Unmarshal(s1Resp.Body.Bytes(), &s1)

	s2Resp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async",
		`{"text":"steer two","agent":"plan","model":{"providerID":"google","modelID":"model-c"}}`)
	var s2 PromptReceipt
	_ = json.Unmarshal(s2Resp.Body.Bytes(), &s2)

	// Recall S1 (non-tail): S2 remains active tail with its metadata, while S1's rollback state splices onto S2.
	rec1 := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/recall-steer", `{"messageID":"`+s1.MessageID+`"}`)
	if rec1.Code != http.StatusOK {
		t.Fatalf("recall S1 = %d %s", rec1.Code, rec1.Body.String())
	}
	var body1 struct {
		PendingMessageIDs []string `json:"pendingMessageIDs"`
	}
	_ = json.Unmarshal(rec1.Body.Bytes(), &body1)
	if len(body1.PendingMessageIDs) != 1 || body1.PendingMessageIDs[0] != s2.MessageID {
		t.Fatalf("expected remaining pending=[%s], got %v", s2.MessageID, body1.PendingMessageIDs)
	}
	if recMid, _ := svc.store.Get(info.ID); recMid.ProviderID != "google" || recMid.ModelID != "model-c" {
		t.Fatalf("expected non-tail recall to keep S2 metadata google/model-c, got %s/%s", recMid.ProviderID, recMid.ModelID)
	}

	// Now recall S2 (tail): must roll all the way back to initial openai/model-a and initR.MessageID in ledger.
	rec2 := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/recall-steer", `{"messageID":"`+s2.MessageID+`"}`)
	if rec2.Code != http.StatusOK {
		t.Fatalf("recall S2 = %d %s", rec2.Code, rec2.Body.String())
	}
	recFinal, _ := svc.store.Get(info.ID)
	if recFinal.Mode != "plan" || recFinal.ProviderID != "openai" || recFinal.ModelID != "model-a" {
		t.Fatalf("expected tail recall to roll back to plan/openai/model-a, got %s/%s/%s", recFinal.Mode, recFinal.ProviderID, recFinal.ModelID)
	}
	if entry, ok := svc.ledger.GetEntry(info.ID); !ok || entry.UserMsgID != initR.MessageID {
		t.Fatalf("expected ledger rolled back to %s, got ok=%v entry=%+v", initR.MessageID, ok, entry)
	}
}

func TestNativeSteerRecallAfterDrainReturns409AndConcurrentRace(t *testing.T) {
	repoDir := initTestGitRepo(t)
	stateRoot := t.TempDir()
	storeDir := filepath.Join(stateRoot, "sessions")
	t.Setenv("HOME", stateRoot)

	wtMgr := worktree.NewManager(repoDir)
	svc := NewService(repoDir, wtMgr, statusbar.NewTracker(), storeDir)
	defer svc.CloseAll()

	started := make(chan struct{}, 1)
	drainNow := make(chan struct{})
	drained := make(chan []NativeSteerItem, 1)
	release := make(chan struct{})

	svc.SetNativeEngine(&scriptedNativeEngine{
		runFn: func(ctx context.Context, req NativeTurnRequest) error {
			select {
			case started <- struct{}{}:
			default:
			}
			for {
				select {
				case <-drainNow:
					drained <- req.SteerDrainItems()
				case <-release:
					req.Emit(NativeEvent{Kind: NativeEventTurnFinish, Step: 1, Finish: "stop"})
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}
		},
	})
	defer close(release)

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	info := createSandboxSession(t, svc, string(RuntimeNative), repoDir, "local")

	initResp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async", `{"text":"start"}`)
	if initResp.Code != http.StatusOK {
		t.Fatalf("init = %d %s", initResp.Code, initResp.Body.String())
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for start")
	}

	// Part A: Deterministic recall after drain returns 409 steer_already_consumed and keeps bubble.
	sResp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async", `{"text":"already consumed steer"}`)
	var sr PromptReceipt
	_ = json.Unmarshal(sResp.Body.Bytes(), &sr)

	drainNow <- struct{}{}
	got := <-drained
	if len(got) != 1 || got[0].UserMsgID != sr.MessageID {
		t.Fatalf("expected drained [%s], got %+v", sr.MessageID, got)
	}

	recResp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/recall-steer", `{"messageID":"`+sr.MessageID+`"}`)
	if recResp.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict after drain, got %d %s", recResp.Code, recResp.Body.String())
	}
	var errBody struct {
		Code              string   `json:"code"`
		MessageID         string   `json:"messageID"`
		PendingMessageIDs []string `json:"pendingMessageIDs"`
	}
	_ = json.Unmarshal(recResp.Body.Bytes(), &errBody)
	if errBody.Code != errCodeSteerAlreadyConsumed || errBody.MessageID != sr.MessageID || len(errBody.PendingMessageIDs) != 0 {
		t.Fatalf("unexpected 409 body: %+v", errBody)
	}
	recAfter, _ := svc.store.Get(info.ID)
	foundTurn := false
	for _, turn := range recAfter.Turns {
		if turn.Info.ID == sr.MessageID {
			foundTurn = true
			break
		}
	}
	if !foundTurn {
		t.Fatalf("expected consumed steer turn %s to stay intact in store after 409", sr.MessageID)
	}

	// Part B: 20 concurrent race iterations between DrainItems and HTTP Recall.
	for i := 0; i < 20; i++ {
		resp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async", `{"text":"race steer"}`)
		if resp.Code != http.StatusOK {
			t.Fatalf("iter %d steer = %d %s", i, resp.Code, resp.Body.String())
		}
		var r PromptReceipt
		_ = json.Unmarshal(resp.Body.Bytes(), &r)

		var wg sync.WaitGroup
		var recallCode int
		var drainedSlice []NativeSteerItem
		gate := make(chan struct{})

		wg.Add(2)
		go func() {
			defer wg.Done()
			<-gate
			rr := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/recall-steer", `{"messageID":"`+r.MessageID+`"}`)
			recallCode = rr.Code
		}()
		go func() {
			defer wg.Done()
			<-gate
			drainNow <- struct{}{}
			drainedSlice = <-drained
		}()
		close(gate)
		wg.Wait()

		consumedByEngine := len(drainedSlice) == 1 && drainedSlice[0].UserMsgID == r.MessageID
		recalledByUser := recallCode == http.StatusOK
		if consumedByEngine == recalledByUser {
			t.Fatalf("iter %d: violated mutual exclusion: consumed=%v recallCode=%d drained=%+v", i, consumedByEngine, recallCode, drainedSlice)
		}
		if !recalledByUser && recallCode != http.StatusConflict {
			t.Fatalf("iter %d: expected 409 when consumed, got %d", i, recallCode)
		}
		curRec, _ := svc.store.Get(info.ID)
		inStore := false
		for _, turn := range curRec.Turns {
			if turn.Info.ID == r.MessageID {
				inStore = true
				break
			}
		}
		if recalledByUser && inStore {
			t.Fatalf("iter %d: recalled steer %s still present in store", i, r.MessageID)
		}
		if consumedByEngine && !inStore {
			t.Fatalf("iter %d: consumed steer %s missing from store", i, r.MessageID)
		}
	}
}

func TestRunnerForegroundCommandDoesNotPromoteWhenSteerRecalledDuringGraceWindow(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell timing test")
	}
	restore := SetRunnerSteerPromoteGraceForTest(120 * time.Millisecond)
	defer restore()

	root := t.TempDir()
	ws := filepath.Join(root, "ws")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	svc := NewService(ws, nil, nil, filepath.Join(root, "sessions.json"))
	defer svc.CloseAll()

	rec := SessionRecord{
		ID:           "ses_recall_grace_1",
		Runtime:      string(RuntimeNative),
		ProviderID:   "anthropic",
		ModelID:      "claude-sonnet-4-5",
		ProjectDir:   ws,
		WorktreePath: ws,
	}
	if err := svc.store.Put(rec); err != nil {
		t.Fatal(err)
	}

	steerQ := &nativeSteerQueue{}
	ap := &activeProcess{
		sessionID:  rec.ID,
		runtime:    string(RuntimeNative),
		done:       make(chan struct{}),
		abortCh:    make(chan struct{}),
		steerQueue: steerQ,
	}
	svc.mu.Lock()
	svc.procs[rec.ID] = ap
	svc.mu.Unlock()
	defer func() {
		svc.mu.Lock()
		delete(svc.procs, rec.ID)
		svc.mu.Unlock()
	}()

	runFn := svc.nativePromotableStreamCommandRunner(rec, ap)

	// Push steer at 20ms, recall it at 45ms (well inside 120ms grace window).
	go func() {
		time.Sleep(20 * time.Millisecond)
		steerQ.PushItem(NativeSteerItem{UserMsgID: "msg_u_grace_1", Prompt: "oops never mind"})
		time.Sleep(25 * time.Millisecond)
		_, _, _, ok := steerQ.RemoveByMsgID("msg_u_grace_1")
		if !ok {
			t.Errorf("expected RemoveByMsgID to find msg_u_grace_1")
		}
	}()

	var outBuf strings.Builder
	out, code, err := runFn(context.Background(), ws, "sleep 0.25; printf 'foreground-finished'", &outBuf, nil)
	if err != nil {
		t.Fatalf("expected command to finish in foreground without promotion after recall, got err=%v", err)
	}
	if code != 0 || out != "foreground-finished" {
		t.Fatalf("unexpected foreground output: code=%d out=%q", code, out)
	}

	// Verify steerNotify re-armed cleanly: a later steer DOES promote a long command.
	go func() {
		time.Sleep(20 * time.Millisecond)
		steerQ.PushItem(NativeSteerItem{UserMsgID: "msg_u_grace_2", Prompt: "real steer"})
	}()
	_, _, promErr := runFn(context.Background(), ws, "sleep 0.50; printf 'done'", nil, nil)
	var bgPromErr *NativeBackgroundPromotedError
	if !errors.As(promErr, &bgPromErr) || bgPromErr == nil {
		t.Fatalf("expected subsequent steer to still trigger promotion, got %v", promErr)
	}
	bgMgr := svc.nativeBackgroundManager(rec)
	_, _ = bgMgr.Stop(context.Background(), bgPromErr.Proc.ProcID)
}

func TestNativeSteerRecallValidationAndRejectionPaths(t *testing.T) {
	repoDir := initTestGitRepo(t)
	stateRoot := t.TempDir()
	storeDir := filepath.Join(stateRoot, "sessions")
	t.Setenv("HOME", stateRoot)

	wtMgr := worktree.NewManager(repoDir)
	svc := NewService(repoDir, wtMgr, statusbar.NewTracker(), storeDir)
	defer svc.CloseAll()

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	info := createSandboxSession(t, svc, string(RuntimeNative), repoDir, "local")

	// Non-POST rejected with 405.
	getRec := httptest.NewRecorder()
	mux.ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, "/api/hoxi/runner/sessions/"+info.ID+"/recall-steer", nil))
	if getRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET recall-steer = %d, want 405", getRec.Code)
	}

	// Missing messageID rejected with 400.
	badRec := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/recall-steer", `{}`)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("empty messageID = %d, want 400", badRec.Code)
	}

	// Unknown session rejected with 404.
	notFoundRec := postRunnerJSON(mux, "/api/hoxi/runner/sessions/ses_missing/recall-steer", `{"messageID":"msg_u_1"}`)
	if notFoundRec.Code != http.StatusNotFound {
		t.Fatalf("unknown session = %d, want 404", notFoundRec.Code)
	}

	// Idle session returns 409 steer_already_consumed.
	idleRec := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/recall-steer", `{"messageID":"msg_u_1"}`)
	if idleRec.Code != http.StatusConflict {
		t.Fatalf("idle session = %d, want 409", idleRec.Code)
	}

	// Subagent session rejected with 409 read-only error.
	subRec := SessionRecord{
		ID:           "ses_sub_recall_1",
		Runtime:      string(RuntimeNative),
		ProjectDir:   repoDir,
		WorktreePath: repoDir,
		Subagent:     true,
		ParentID:     info.ID,
	}
	if err := svc.store.Put(subRec); err != nil {
		t.Fatal(err)
	}
	subResp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+subRec.ID+"/recall-steer", `{"messageID":"msg_u_1"}`)
	if subResp.Code != http.StatusConflict {
		t.Fatalf("subagent session = %d, want 409", subResp.Code)
	}

	// Mismatched ?directory= must be rejected with 403 and leave active pending steer untouched.
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	svc.SetNativeEngine(&scriptedNativeEngine{
		runFn: func(ctx context.Context, req NativeTurnRequest) error {
			select {
			case started <- struct{}{}:
			default:
			}
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
			req.Emit(NativeEvent{Kind: NativeEventTurnFinish, Step: 1, Finish: "stop"})
			return nil
		},
	})
	initResp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async", `{"text":"hold turn"}`)
	if initResp.Code != http.StatusOK {
		t.Fatalf("init prompt = %d %s", initResp.Code, initResp.Body.String())
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for engine start")
	}
	steerResp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async", `{"text":"keep me pending"}`)
	if steerResp.Code != http.StatusOK {
		t.Fatalf("steer prompt = %d %s", steerResp.Code, steerResp.Body.String())
	}
	var steerReceipt PromptReceipt
	if err := json.Unmarshal(steerResp.Body.Bytes(), &steerReceipt); err != nil {
		t.Fatalf("decode steer receipt: %v", err)
	}
	otherDir := t.TempDir()
	wrongDirResp := postRunnerJSON(mux,
		"/api/hoxi/runner/sessions/"+info.ID+"/recall-steer?directory="+otherDir,
		`{"messageID":"`+steerReceipt.MessageID+`"}`)
	if wrongDirResp.Code != http.StatusForbidden {
		t.Fatalf("mismatched directory recall = %d %s, want 403", wrongDirResp.Code, wrongDirResp.Body.String())
	}
	if pending := svc.pendingSteerSessions()[info.ID]; len(pending) != 1 || pending[0] != steerReceipt.MessageID {
		t.Fatalf("mismatched directory recall mutated pending steer queue: %v", pending)
	}
	close(release)
	for dl := time.Now().Add(4 * time.Second); svc.isSessionBusy(info.ID) && time.Now().Before(dl); {
		time.Sleep(15 * time.Millisecond)
	}
}
