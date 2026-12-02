package runner

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/statusbar"
	"github.com/hoxiai/hoxi/internal/worktree"
)

func TestNativeTurnErrorWithQueuedSteerClearsLedger(t *testing.T) {
	repoDir := initTestGitRepo(t)
	stateRoot := t.TempDir()
	storeDir := filepath.Join(stateRoot, "sessions")
	t.Setenv("HOME", stateRoot)

	wtMgr := worktree.NewManager(repoDir)
	svc := NewService(repoDir, wtMgr, statusbar.NewTracker(), storeDir)
	defer svc.CloseAll()

	started := make(chan struct{}, 1)
	releaseErr := make(chan struct{})
	svc.SetNativeEngine(&scriptedNativeEngine{
		runFn: func(ctx context.Context, req NativeTurnRequest) error {
			select {
			case started <- struct{}{}:
			default:
			}
			select {
			case <-releaseErr:
			case <-ctx.Done():
				return ctx.Err()
			}
			return errors.New("upstream 500 failure")
		},
	})

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	info := createSandboxSession(t, svc, string(RuntimeNative), repoDir, "local")
	initResp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async",
		`{"text":"initial work","agent":"plan","model":{"providerID":"openai","modelID":"model-a"}}`)
	if initResp.Code != http.StatusOK {
		t.Fatalf("init prompt = %d %s", initResp.Code, initResp.Body.String())
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for native turn to start")
	}

	steerResp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async",
		`{"text":"queued steer before error","agent":"build","model":{"providerID":"anthropic","modelID":"claude-sonnet"}}`)
	if steerResp.Code != http.StatusOK {
		t.Fatalf("steer prompt = %d %s", steerResp.Code, steerResp.Body.String())
	}
	var steerReceipt struct {
		MessageID string `json:"messageID"`
	}
	if err := json.Unmarshal(steerResp.Body.Bytes(), &steerReceipt); err != nil || steerReceipt.MessageID == "" {
		t.Fatalf("failed to decode steer receipt: %v %s", err, steerResp.Body.String())
	}
	if entry, ok := svc.ledger.GetEntry(info.ID); !ok || entry.UserMsgID != steerReceipt.MessageID {
		t.Fatalf("expected ledger inflight entry to track steer %s before error, got ok=%v entry=%+v",
			steerReceipt.MessageID, ok, entry)
	}

	close(releaseErr)
	for dl := time.Now().Add(4 * time.Second); svc.isSessionBusy(info.ID) && time.Now().Before(dl); {
		time.Sleep(15 * time.Millisecond)
	}
	if svc.isSessionBusy(info.ID) {
		t.Fatal("session stayed busy after turn error")
	}
	if entry, stillInflight := svc.ledger.GetEntry(info.ID); stillInflight {
		t.Fatalf("expected task ledger to clear queued steer entry on turn error, got %+v", entry)
	}
	if pending := svc.pendingSteerSessions(); len(pending) != 0 {
		t.Fatalf("expected no pending steers after turn error, got %v", pending)
	}
}

func TestNativeSteerCommitClosedRollsBackAndStartsFreshTurn(t *testing.T) {
	t.Run("rollback_cleans_speculative_state_and_allows_readmission", func(t *testing.T) {
		repoDir := initTestGitRepo(t)
		stateRoot := t.TempDir()
		storeDir := filepath.Join(stateRoot, "sessions")
		t.Setenv("HOME", stateRoot)

		wtMgr := worktree.NewManager(repoDir)
		svc := NewService(repoDir, wtMgr, statusbar.NewTracker(), storeDir)
		defer svc.CloseAll()

		info := createSandboxSession(t, svc, string(RuntimeNative), repoDir, "local")
		initMsgID := "msg_u_init_1"
		steerMsgID := "msg_u_steer_rollback"
		clientReqID := "req_steer_rollback_1"

		if _, _, err := svc.store.UpdateWithoutActivity(info.ID, func(rec *SessionRecord) {
			rec.Mode = "build"
			rec.ProviderID = "anthropic"
			rec.ModelID = "claude-sonnet"
			rec.Turns = append(rec.Turns, MessageTurn{
				Info:  MessageInfo{ID: steerMsgID, SessionID: info.ID, Role: "user"},
				Parts: []MessagePart{{ID: "prt_1", SessionID: info.ID, MessageID: steerMsgID, Type: "text", Text: "speculative"}},
			})
			rec.Snapshots = map[string]string{steerMsgID: "snap_tree_1"}
		}); err != nil {
			t.Fatalf("seed session record: %v", err)
		}
		svc.recordUserSkillOverride(steerMsgID, "speculative", &SkillSelection{Key: "skl_1", Name: "demo"})
		prevEntry := InflightTurnEntry{
			SessionID:  info.ID,
			UserMsgID:  initMsgID,
			Mode:       "plan",
			ProviderID: "openai",
			ModelID:    "model-a",
			PromptText: "initial",
		}
		svc.ledger.PutEntry(prevEntry)
		svc.ledger.UpdateSteer(info.ID, steerMsgID, "build", "anthropic", "claude-sonnet", "", "speculative")
		if adm := svc.ledger.AdmitRequest(RequestKindPrompt, info.ID, info.ID, clientReqID, "digest-1", nil); adm.State != RequestAdmissionNew {
			t.Fatalf("expected initial request admission new, got %+v", adm)
		}

		ap := &activeProcess{sessionID: info.ID, runtime: string(RuntimeNative)}
		svc.rollbackUncommittedNativeSteer(info.ID, ap, steerMsgID, clientReqID, "plan", "openai", "model-a", &prevEntry)

		if _, exists := svc.userSkillByMsg.Load(steerMsgID); exists {
			t.Fatal("expected userSkillByMsg entry to be removed on rollback")
		}
		rec, ok := svc.store.Get(info.ID)
		if !ok {
			t.Fatal("expected session in store")
		}
		for _, turn := range rec.Turns {
			if turn.Info.ID == steerMsgID {
				t.Fatalf("expected speculative steer turn %s to be removed", steerMsgID)
			}
		}
		if _, hasSnap := rec.Snapshots[steerMsgID]; hasSnap {
			t.Fatal("expected speculative snapshot to be removed")
		}
		if rec.Mode != "plan" || rec.ProviderID != "openai" || rec.ModelID != "model-a" {
			t.Fatalf("expected metadata restored to plan/openai/model-a, got %s/%s/%s", rec.Mode, rec.ProviderID, rec.ModelID)
		}
		if entry, exists := svc.ledger.GetEntry(info.ID); exists {
			t.Fatalf("expected non-restarting rollback to clear inflight entry for steer, got %+v", entry)
		}
		if retry := svc.ledger.AdmitRequest(RequestKindPrompt, info.ID, info.ID, clientReqID, "digest-1", nil); retry.State != RequestAdmissionNew {
			t.Fatalf("expected rolled-back clientRequestId to be re-admittable, got %+v", retry)
		}

		// When the active process is restarting, rollback must restore prevLedger rather than wiping it.
		svc.ledger.PutEntry(prevEntry)
		svc.ledger.UpdateSteer(info.ID, steerMsgID, "build", "anthropic", "claude-sonnet", "", "speculative")
		ap.markRestarting()
		svc.rollbackUncommittedNativeSteer(info.ID, ap, steerMsgID, "", "plan", "openai", "model-a", &prevEntry)
		got, exists := svc.ledger.GetEntry(info.ID)
		if !exists || got.UserMsgID != initMsgID {
			t.Fatalf("expected restarting rollback to restore prevLedger (%s), got exists=%v entry=%+v", initMsgID, exists, got)
		}
	})

	t.Run("closed_queue_falls_through_to_fresh_turn", func(t *testing.T) {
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
				calls = append(calls, req)
				callIdx := len(calls)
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
					req.Emit(NativeEvent{Kind: NativeEventTextStart, Step: 1, PartID: "txt_1"})
					req.Emit(NativeEvent{Kind: NativeEventTextEnd, Step: 1, PartID: "txt_1", Text: "first done"})
					return nil
				}
				req.Emit(NativeEvent{Kind: NativeEventTextStart, Step: 1, PartID: "txt_1"})
				req.Emit(NativeEvent{Kind: NativeEventTextEnd, Step: 1, PartID: "txt_1", Text: "fresh turn ok"})
				return nil
			},
		})

		mux := http.NewServeMux()
		svc.RegisterRoutes(mux)

		info := createSandboxSession(t, svc, string(RuntimeNative), repoDir, "local")
		if resp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async", `{"text":"first turn"}`); resp.Code != http.StatusOK {
			t.Fatalf("first prompt = %d %s", resp.Code, resp.Body.String())
		}
		select {
		case <-firstStarted:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for first turn")
		}

		// Close the steer queue before releasing the first turn to simulate the
		// tail window where the queue is already closed while ap is still in s.procs.
		svc.mu.Lock()
		ap := svc.procs[info.ID]
		svc.mu.Unlock()
		if ap == nil || ap.steerQueue == nil {
			t.Fatal("expected active native process with steerQueue")
		}
		ap.steerQueue.CloseAndClear()

		// Submit a second prompt concurrently; it must wait for the first turn to
		// exit instead of dropping and launch a brand-new RunTurn.
		secondDone := make(chan int, 1)
		go func() {
			resp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async",
				`{"text":"second prompt after close","clientRequestId":"req_after_close"}`)
			secondDone <- resp.Code
		}()

		time.Sleep(40 * time.Millisecond)
		close(releaseFirst)

		select {
		case code := <-secondDone:
			if code != http.StatusOK {
				t.Fatalf("second prompt status = %d", code)
			}
		case <-time.After(4 * time.Second):
			t.Fatal("timed out waiting for second prompt response")
		}

		for dl := time.Now().Add(4 * time.Second); svc.isSessionBusy(info.ID) && time.Now().Before(dl); {
			time.Sleep(15 * time.Millisecond)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(calls) != 2 {
			t.Fatalf("expected 2 RunTurn calls (fresh turn after closed queue), got %d", len(calls))
		}
		if !strings.Contains(calls[1].UserPrompt, "second prompt after close") {
			t.Fatalf("expected second RunTurn to carry follow-up prompt, got %q", calls[1].UserPrompt)
		}
	})
}

func TestNativeSteerTurnReturnsFalseWhenQueueClosed(t *testing.T) {
	t.Parallel()

	// Case 1: CloseAndClear wakes a TryCloseForFinish waiter blocked on an in-flight push,
	// rejects the late CommitPush, and makes steerNativeTurn return false.
	q := &nativeSteerQueue{}
	if !q.BeginPush() {
		t.Fatal("BeginPush on open queue must succeed")
	}

	waitDone := make(chan bool, 1)
	go func() {
		waitDone <- q.TryCloseForFinish(context.Background())
	}()
	select {
	case got := <-waitDone:
		t.Fatalf("TryCloseForFinish returned %v while push was still in flight", got)
	case <-time.After(30 * time.Millisecond):
	}

	if q.CloseAndClear() {
		t.Fatal("CloseAndClear on empty queue must report had=false")
	}
	select {
	case closed := <-waitDone:
		if !closed {
			t.Fatal("TryCloseForFinish must return true once CloseAndClear closes the queue")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("TryCloseForFinish remained blocked after CloseAndClear")
	}
	if q.CommitPush(NativeSteerItem{UserMsgID: "msg_u_late", Prompt: "late"}) {
		t.Fatal("CommitPush must return false once queue is closed by CloseAndClear")
	}

	svc := &Service{procs: map[string]*activeProcess{
		"ses_closed": {
			sessionID:  "ses_closed",
			runtime:    string(RuntimeNative),
			steerQueue: q,
		},
	}}
	if svc.steerNativeTurn("ses_closed", "hello") {
		t.Fatal("steerNativeTurn must return false when queue is closed")
	}

	// Case 2: CloseAndClear on a non-empty queue drops items and records DroppedUserMsgIDs.
	q2 := &nativeSteerQueue{}
	if !q2.PushItem(NativeSteerItem{UserMsgID: "msg_u_drop_1", Prompt: "queued"}) {
		t.Fatal("PushItem on open queue must succeed")
	}
	if !q2.CloseAndClear() {
		t.Fatal("CloseAndClear must report that pending items were dropped")
	}
	if dropped := q2.DroppedUserMsgIDs(); len(dropped) != 1 || dropped[0] != "msg_u_drop_1" {
		t.Fatalf("expected DroppedUserMsgIDs=[msg_u_drop_1], got %v", dropped)
	}
}

func TestNativePartScopeNextRunPreventsSameAsstCollision(t *testing.T) {
	t.Parallel()
	var scope nativePartScope

	// Run 1 binds raw "text_1" to msg_a_1.
	a1, p1 := scope.bind("msg_a_1", "text_1")
	if a1 != "msg_a_1" || p1 != "prt_msg_a_1_text_1" {
		t.Fatalf("unexpected run 1 bind: (%q, %q)", a1, p1)
	}

	// Advancing to run 2 with a new assistant message must NOT reuse msg_a_1.
	scope.nextRun()
	a2, p2 := scope.bind("msg_a_2", "text_1")
	if a2 != "msg_a_2" || p2 != "prt_msg_a_2_text_1" {
		t.Fatalf("expected run 2 to bind to msg_a_2, got (%q, %q)", a2, p2)
	}

	// Advancing to run 3 while reusing the SAME assistant message (e.g. synthetic
	// empty-UserMsgID steer) must still mint a distinct part ID so run 2's part is preserved.
	scope.nextRun()
	a3, p3 := scope.bind("msg_a_2", "text_1")
	if a3 != "msg_a_2" {
		t.Fatalf("expected run 3 to target msg_a_2, got %q", a3)
	}
	if p3 == p2 || p3 != "prt_msg_a_2_c1_text_1" {
		t.Fatalf("expected run 3 same-asst part ID to be prt_msg_a_2_c1_text_1 (distinct from %q), got %q", p2, p3)
	}
	// Subsequent delta for the same raw "text_1" within run 3 must resolve to p3.
	a3b, p3b := scope.bind("msg_a_2", "text_1")
	if a3b != a3 || p3b != p3 {
		t.Fatalf("expected repeated bind in same run to return (%q, %q), got (%q, %q)", a3, p3, a3b, p3b)
	}
}

func TestNativeLateSteerSyntheticPreservesCompletedAssistantInHistory(t *testing.T) {
	repoDir := initTestGitRepo(t)
	stateRoot := t.TempDir()
	storeDir := filepath.Join(stateRoot, "sessions")
	t.Setenv("HOME", stateRoot)

	wtMgr := worktree.NewManager(repoDir)
	svc := NewService(repoDir, wtMgr, statusbar.NewTracker(), storeDir)
	defer svc.CloseAll()

	info := createSandboxSession(t, svc, string(RuntimeNative), repoDir, "local")
	populatedAsstID := "msg_a_populated"
	emptyAsstID := "msg_a_empty"
	if _, _, err := svc.store.UpdateWithoutActivity(info.ID, func(rec *SessionRecord) {
		rec.Turns = []MessageTurn{
			{
				Info:  MessageInfo{ID: "msg_u_1", SessionID: info.ID, Role: "user"},
				Parts: []MessagePart{{ID: "prt_u1", SessionID: info.ID, MessageID: "msg_u_1", Type: "text", Text: "hello"}},
			},
			{
				Info:  MessageInfo{ID: populatedAsstID, SessionID: info.ID, Role: "assistant", ParentID: "msg_u_1"},
				Parts: []MessagePart{{ID: "prt_a1", SessionID: info.ID, MessageID: populatedAsstID, Type: "text", Text: "Completed answer."}},
			},
			{
				Info: MessageInfo{ID: emptyAsstID, SessionID: info.ID, Role: "assistant", ParentID: "msg_u_1"},
			},
		}
	}); err != nil {
		t.Fatalf("seed turns: %v", err)
	}
	rec, _ := svc.store.Get(info.ID)
	q := &nativeSteerQueue{}
	items := []NativeSteerItem{{Prompt: "synthetic follow-up"}}

	// Synthetic steer keeps curAsstID on the populated assistant turn: must NOT drop it from history.
	next, _ := svc.prepareLateSteerTurnRequest(rec, NativeTurnRequest{SessionID: info.ID}, q, items, populatedAsstID, "build", "openai", "gpt-5", "")
	foundPopulated := false
	for _, msg := range next.History {
		for _, blk := range msg.Content {
			if msg.Role == "assistant" && strings.Contains(blk.Text, "Completed answer.") {
				foundPopulated = true
			}
		}
	}
	if !foundPopulated {
		t.Fatalf("expected populated assistant turn to stay in history for synthetic steer, got %+v", next.History)
	}
}
