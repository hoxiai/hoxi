package runner

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/statusbar"
	"github.com/hoxiai/hoxi/internal/worktree"
)

func TestNativeSteerQueueAppendDoesNotInterrupt(t *testing.T) {
	q := &nativeSteerQueue{}
	notifyBefore := q.NotifyCh()

	if !q.PushItem(NativeSteerItem{
		UserMsgID:       "msg_append_1",
		Prompt:          "also add unit tests",
		NonInterrupting: true,
	}) {
		t.Fatal("expected PushItem for append to succeed")
	}

	if q.HasPending() {
		t.Fatal("HasPending() must stay false for non-interrupting append items")
	}
	if !q.HasAnyPending() {
		t.Fatal("HasAnyPending() must be true for queued append items")
	}
	select {
	case <-notifyBefore:
		t.Fatal("NotifyCh must not fire for non-interrupting append items")
	default:
	}
	select {
	case <-q.NotifyCh():
		t.Fatal("subsequent NotifyCh must stay open when only append items are queued")
	default:
	}
	if ids := q.PendingMessageIDs(); len(ids) != 1 || ids[0] != "msg_append_1" {
		t.Fatalf("PendingMessageIDs = %v, want [msg_append_1]", ids)
	}

	// Pushing an interrupting steer later must immediately wake NotifyCh and
	// flip HasPending() to true while preserving FIFO order on drain.
	if !q.PushItem(NativeSteerItem{
		UserMsgID: "msg_interrupt_1",
		Prompt:    "stop and switch direction",
	}) {
		t.Fatal("expected PushItem for interrupt to succeed")
	}
	if !q.HasPending() {
		t.Fatal("HasPending() must become true once an interrupting steer is pushed")
	}
	select {
	case <-notifyBefore:
	default:
		t.Fatal("NotifyCh must fire when an interrupting steer is pushed")
	}

	drained := q.DrainItems()
	if len(drained) != 2 || drained[0].UserMsgID != "msg_append_1" || drained[1].UserMsgID != "msg_interrupt_1" {
		t.Fatalf("unexpected drained items: %+v", drained)
	}
	if q.HasPending() || q.HasAnyPending() {
		t.Fatal("queue must be empty after DrainItems")
	}
}

func TestPromptSteerModeValidationAndDigest(t *testing.T) {
	base := PromptRequest{Text: "implement feature", Agent: "build"}
	asInterrupt := base
	asInterrupt.SteerMode = SteerModeInterrupt
	asAppend := base
	asAppend.SteerMode = SteerModeAppend

	dBase := PromptRequestDigest("ses_1", base)
	dInt := PromptRequestDigest("ses_1", asInterrupt)
	dApp := PromptRequestDigest("ses_1", asAppend)
	if dBase != dInt {
		t.Fatalf("empty and explicit interrupt steerMode should share canonical digest: %s vs %s", dBase, dInt)
	}
	if dBase == dApp {
		t.Fatal("PromptRequestDigest must distinguish steerMode=append from interrupt")
	}

	repoDir := initTestGitRepo(t)
	stateRoot := t.TempDir()
	t.Setenv("HOME", stateRoot)
	wtMgr := worktree.NewManager(repoDir)
	svc := NewService(repoDir, wtMgr, statusbar.NewTracker(), filepath.Join(stateRoot, "sessions"))
	defer svc.CloseAll()

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	info := createSandboxSession(t, svc, string(RuntimeNative), repoDir, "local")

	resp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async",
		`{"text":"bad mode","steerMode":"teleport","model":{"providerID":"openai","modelID":"gpt-5"}}`)
	if resp.Code != http.StatusBadRequest {
		t.Fatalf("invalid steerMode status = %d %s, want 400", resp.Code, resp.Body.String())
	}
}

func TestNativeSteerAppendEndToEndWithoutInterruptingStep(t *testing.T) {
	repoDir := initTestGitRepo(t)
	stateRoot := t.TempDir()
	t.Setenv("HOME", stateRoot)

	wtMgr := worktree.NewManager(repoDir)
	svc := NewService(repoDir, wtMgr, statusbar.NewTracker(), filepath.Join(stateRoot, "sessions"))
	defer svc.CloseAll()

	step1Started := make(chan struct{}, 1)
	allowStep1Finish := make(chan struct{})
	var (
		mu             sync.Mutex
		hasPendingSeen bool
		notifyFired    bool
		drainedPrompts []string
	)

	svc.SetNativeEngine(&scriptedNativeEngine{
		runFn: func(ctx context.Context, req NativeTurnRequest) error {
			notifyCh := req.SteerNotify()
			step1Started <- struct{}{}
			select {
			case <-notifyCh:
				mu.Lock()
				notifyFired = true
				mu.Unlock()
			case <-allowStep1Finish:
			case <-ctx.Done():
				return ctx.Err()
			}
			mu.Lock()
			hasPendingSeen = req.SteerHasPending()
			mu.Unlock()

			// Step boundary drain picks up non-interrupting appended tasks.
			for _, item := range req.SteerDrainItems() {
				mu.Lock()
				drainedPrompts = append(drainedPrompts, item.Prompt)
				mu.Unlock()
			}
			req.Emit(NativeEvent{Kind: NativeEventTextStart, Step: 2, PartID: "txt_done"})
			req.Emit(NativeEvent{Kind: NativeEventTextEnd, Step: 2, PartID: "txt_done", Text: "both tasks done"})
			req.Emit(NativeEvent{Kind: NativeEventTurnFinish, Step: 2, Finish: "stop"})
			return nil
		},
	})

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	info := createSandboxSession(t, svc, string(RuntimeNative), repoDir, "local")

	initResp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async",
		`{"text":"refactor handler","agent":"build","model":{"providerID":"openai","modelID":"model-a"}}`)
	if initResp.Code != http.StatusOK {
		t.Fatalf("init prompt = %d %s", initResp.Code, initResp.Body.String())
	}
	select {
	case <-step1Started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for step 1")
	}

	appendResp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async",
		`{"text":"also update docs","agent":"build","steerMode":"append","model":{"providerID":"openai","modelID":"model-a"}}`)
	if appendResp.Code != http.StatusOK {
		t.Fatalf("append prompt = %d %s", appendResp.Code, appendResp.Body.String())
	}

	// Give a brief window to prove notifyCh does NOT fire prematurely.
	time.Sleep(40 * time.Millisecond)
	close(allowStep1Finish)

	for dl := time.Now().Add(4 * time.Second); svc.isSessionBusy(info.ID) && time.Now().Before(dl); {
		time.Sleep(15 * time.Millisecond)
	}
	if svc.isSessionBusy(info.ID) {
		t.Fatal("session remained busy after appended task drained")
	}

	mu.Lock()
	defer mu.Unlock()
	if notifyFired {
		t.Fatal("SteerNotify must NOT fire for steerMode=append")
	}
	if hasPendingSeen {
		t.Fatal("SteerHasPending must remain false for steerMode=append")
	}
	if len(drainedPrompts) != 1 {
		t.Fatalf("expected 1 drained prompt at step boundary, got %d: %v", len(drainedPrompts), drainedPrompts)
	}
	if !strings.Contains(drainedPrompts[0], "also update docs") || !strings.Contains(drainedPrompts[0], "Additional task appended by user") {
		t.Fatalf("unexpected delivered append prompt: %q", drainedPrompts[0])
	}

	rec, ok := svc.store.Get(info.ID)
	if !ok {
		t.Fatal("session not found")
	}
	foundAppendTurn := false
	for _, turn := range rec.Turns {
		if turn.Info.Role == "user" && turn.Info.SteerMode == SteerModeAppend {
			foundAppendTurn = true
			if turn.Info.SteerDelivery != steerConsumed {
				t.Fatalf("append turn SteerDelivery = %q, want %q", turn.Info.SteerDelivery, steerConsumed)
			}
			if len(turn.Parts) == 0 || turn.Parts[0].Text != "also update docs" {
				t.Fatalf("visible stored user text should remain clean, got %+v", turn.Parts)
			}
		}
	}
	if !foundAppendTurn {
		t.Fatal("expected persisted user turn with steerMode=append")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if out, err := svc.WaitTurnOutcome(ctx, info.ID, rec.Turns[0].Info.ID); err != nil || out != "both tasks done" {
		t.Fatalf("original turn lost its outcome after append: %q %v", out, err)
	}
}

func TestNativeSteerAppendDoesNotAbortBusyCLISession(t *testing.T) {
	repoDir := initTestGitRepo(t)
	stateRoot := t.TempDir()
	t.Setenv("HOME", stateRoot)
	// Discovery runs before busy admission. Provide an executable placeholder
	// that cannot launch a real CLI, even on a developer's machine.
	bin := filepath.Join(stateRoot, "agy.exe")
	if err := os.WriteFile(bin, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGY_BIN", bin)

	wtMgr := worktree.NewManager(repoDir)
	svc := NewService(repoDir, wtMgr, statusbar.NewTracker(), filepath.Join(stateRoot, "sessions"))
	defer svc.CloseAll()

	info := createSandboxSession(t, svc, string(RuntimeAntigravity), repoDir, "local")
	ap := &activeProcess{
		sessionID: info.ID,
		runtime:   string(RuntimeAntigravity),
		done:      make(chan struct{}),
		abortCh:   make(chan struct{}),
		cancel:    func() {},
	}
	svc.mu.Lock()
	svc.procs[info.ID] = ap
	svc.mu.Unlock()
	defer func() {
		svc.mu.Lock()
		delete(svc.procs, info.ID)
		svc.mu.Unlock()
		close(ap.done)
	}()

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	resp := postRunnerJSON(mux, "/api/hoxi/runner/sessions/"+info.ID+"/prompt_async",
		`{"text":"do not abort me","steerMode":"append"}`)
	if resp.Code != http.StatusConflict {
		t.Fatalf("busy non-native append status = %d %s, want 409", resp.Code, resp.Body.String())
	}
	if ap.wasAborted() || ap.wasSteered() {
		t.Fatal("steerMode=append must never abort or steer an active non-native CLI process")
	}
}
