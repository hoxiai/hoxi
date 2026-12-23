package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeTurnEngine is a minimal OpenCode engine: POST /message streams one
// assistant reply over /event, then returns (or blocks until released).
func fakeTurnEngine(t *testing.T, reply string, hold <-chan struct{}, aborts *atomic.Int32) (*httptest.Server, <-chan struct{}) {
	t.Helper()
	started := make(chan struct{})
	ready := sync.OnceFunc(func() { close(started) })
	events := make(chan SSEEvent, 16)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/session":
			writeJSON(w, 200, SessionInfo{ID: "ses_engine"})
		case r.URL.Path == "/event":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			for {
				select {
				case <-r.Context().Done():
					return
				case evt := <-events:
					raw, _ := json.Marshal(evt)
					fmt.Fprintf(w, "data: %s\n\n", raw)
					w.(http.Flusher).Flush()
				}
			}
		case r.URL.Path == "/session/ses_engine/abort":
			aborts.Add(1)
			writeJSON(w, 200, true)
		case r.URL.Path == "/session/ses_engine/message" && r.Method == http.MethodPost:
			ready()
			now := time.Now().UnixMilli()
			msg := MessageInfo{ID: "msg_reply", SessionID: "ses_engine", Role: "assistant", Time: MessageTime{Created: now, Completed: now}, Finish: "stop"}
			part := MessagePart{ID: "prt_reply", MessageID: msg.ID, SessionID: "ses_engine", Type: "text", Text: reply}
			events <- SSEEvent{Type: "message.updated", Properties: map[string]interface{}{"info": msg}}
			events <- SSEEvent{Type: "message.part.updated", Properties: map[string]interface{}{"part": part}}
			if hold != nil {
				select {
				case <-hold:
				case <-r.Context().Done():
					return
				}
			}
			time.Sleep(50 * time.Millisecond) // let the stream deliver before the turn ends
			writeJSON(w, 200, map[string]interface{}{"ok": true})
		case r.Method == http.MethodGet:
			writeJSON(w, 200, []MessageTurn{})
		default:
			writeJSON(w, 200, map[string]interface{}{})
		}
	}))
	t.Cleanup(server.Close)
	return server, started
}

// On Windows the real Git and session-store work around the stub HTTP request
// can take over ten seconds when native CI runs multiple packages at once.
func runTestTurnTimeout() time.Duration {
	if runtime.GOOS == "windows" {
		return 30 * time.Second
	}
	return 10 * time.Second
}

func newRunTestService(t *testing.T, engineURL string) (*Service, string) {
	t.Helper()
	root := t.TempDir()
	svc := NewService(root, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	svc.ConfigureOpenCode(engineURL, "secret")
	info, status, err := svc.CreateConversation(context.Background(), CreateSessionRequest{
		Title: "Convoy · test", Directory: root, Runtime: "opencode", ProviderID: "provider", ModelID: "model",
	}, "")
	if err != nil {
		t.Fatalf("CreateConversation: %d %v", status, err)
	}
	return svc, info.ID
}

func TestCloseAllWaitsForTurnTeardownAfterCancelingAllTurns(t *testing.T) {
	svc := NewService(t.TempDir(), nil, nil, filepath.Join(t.TempDir(), "sessions"))
	firstCtx, firstCancel := context.WithCancel(context.Background())
	defer firstCancel()
	secondCtx, secondCancel := context.WithCancel(context.Background())
	defer secondCancel()
	first := &activeProcess{cancel: firstCancel, done: make(chan struct{})}
	second := &activeProcess{cancel: secondCancel, done: make(chan struct{})}
	svc.procs["ses_first"], svc.procs["ses_second"] = first, second
	closed := make(chan struct{})
	go func() {
		svc.CloseAll()
		close(closed)
	}()
	defer func() {
		close(first.done)
		close(second.done)
		select {
		case <-closed:
		case <-time.After(time.Second):
			t.Error("CloseAll did not return after turn teardown finished")
		}
	}()
	for _, ctx := range []context.Context{firstCtx, secondCtx} {
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
			t.Fatal("CloseAll must cancel all turns before waiting for teardown")
		}
	}
	select {
	case <-closed:
		t.Fatal("CloseAll returned before the turns finished their final flush")
	case <-time.After(30 * time.Millisecond):
	}
}

func TestRunPromptAndWaitReturnsAssistantText(t *testing.T) {
	t.Parallel()
	var aborts atomic.Int32
	engine, _ := fakeTurnEngine(t, "convoy task done", nil, &aborts)
	svc, id := newRunTestService(t, engine.URL)
	if _, ok := svc.Store().Get(id); !ok {
		t.Fatal("conversation was not stored on the session plane")
	}

	ctx, cancel := context.WithTimeout(t.Context(), runTestTurnTimeout())
	defer cancel()
	text, err := svc.RunPromptAndWait(ctx, id, PromptRequest{Text: "do the task", Agent: "build"})
	if err != nil {
		t.Fatalf("RunPromptAndWait: %v", err)
	}
	if text != "convoy task done" {
		t.Fatalf("assistant text = %q", text)
	}
	svc.mu.Lock()
	busy := svc.procs[id] != nil
	svc.mu.Unlock()
	if busy {
		t.Fatal("turn still registered as running after RunPromptAndWait returned")
	}
}

func TestRunPromptAndWaitAbortsOnCancel(t *testing.T) {
	t.Parallel()
	var aborts atomic.Int32
	hold := make(chan struct{})
	defer close(hold)
	engine, started := fakeTurnEngine(t, "partial", hold, &aborts)
	svc, id := newRunTestService(t, engine.URL)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := svc.RunPromptAndWait(ctx, id, PromptRequest{Text: "long task"})
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("turn ended before cancellation: %v", err)
	case <-time.After(runTestTurnTimeout()):
		t.Fatal("turn never reached the engine")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("RunPromptAndWait did not return after cancel")
	}
	svc.mu.Lock()
	busy := svc.procs[id] != nil
	svc.mu.Unlock()
	if busy {
		t.Fatal("cancelled turn is still running")
	}
}

func TestStartPromptIfIdleDoesNotSteerBusySession(t *testing.T) {
	t.Parallel()
	var aborts atomic.Int32
	hold := make(chan struct{})
	engine, started := fakeTurnEngine(t, "first reply", hold, &aborts)
	svc, id := newRunTestService(t, engine.URL)

	ctx, cancel := context.WithTimeout(t.Context(), runTestTurnTimeout())
	defer cancel()

	// Start a blocking turn on the session.
	firstDone := make(chan error, 1)
	go func() {
		_, err := svc.RunPromptAndWait(ctx, id, PromptRequest{Text: "user active turn", Agent: "build"})
		firstDone <- err
	}()
	select {
	case <-started:
	case err := <-firstDone:
		close(hold)
		t.Fatalf("first turn ended before release: %v", err)
	case <-ctx.Done():
		close(hold)
		t.Fatal("first turn never reached the engine")
	}
	if !svc.IsSessionBusy(id) {
		close(hold)
		t.Fatal("expected session to become busy")
	}

	// StartPromptIfIdle must return (false, nil) and NOT steer or abort the active turn.
	dispatched, err := svc.StartPromptIfIdle(ctx, id, PromptRequest{Text: "convoy wrap-up", Agent: "build"})
	if err != nil {
		close(hold)
		t.Fatalf("StartPromptIfIdle while busy returned error: %v", err)
	}
	if dispatched {
		close(hold)
		t.Fatal("StartPromptIfIdle must not dispatch while session is busy")
	}
	if aborts.Load() != 0 {
		close(hold)
		t.Fatalf("StartPromptIfIdle must not abort active turn, aborts=%d", aborts.Load())
	}

	// WaitSessionIdle must wait until the active turn completes.
	waitDone := make(chan error, 1)
	go func() {
		waitDone <- svc.WaitSessionIdle(ctx, id)
	}()
	select {
	case wErr := <-waitDone:
		close(hold)
		t.Fatalf("WaitSessionIdle returned while session was still busy: %v", wErr)
	case <-time.After(60 * time.Millisecond):
	}

	close(hold)
	if err := <-firstDone; err != nil {
		t.Fatalf("first turn failed: %v", err)
	}
	if err := <-waitDone; err != nil {
		t.Fatalf("WaitSessionIdle after release: %v", err)
	}

	// Now StartPromptIfIdle must succeed with an independent turn budget.
	ctx, cancel = context.WithTimeout(t.Context(), runTestTurnTimeout())
	defer cancel()
	dispatched, err = svc.StartPromptIfIdle(ctx, id, PromptRequest{Text: "convoy wrap-up", Agent: "build"})
	if err != nil || !dispatched {
		t.Fatalf("StartPromptIfIdle after idle: dispatched=%v err=%v", dispatched, err)
	}
	if err := svc.WaitSessionIdle(ctx, id); err != nil {
		t.Fatalf("WaitSessionIdle after wrap-up: %v", err)
	}
	if err := svc.WaitSessionIdle(ctx, "ses_does_not_exist"); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("WaitSessionIdle missing session = %v, want ErrSessionNotFound", err)
	}
}

func TestRunPromptAndWaitReturnsErrTurnAbortedWhenSessionAbortedExternally(t *testing.T) {
	t.Parallel()
	var aborts atomic.Int32
	hold := make(chan struct{})
	defer close(hold)
	engine, started := fakeTurnEngine(t, "partial output before stop", hold, &aborts)
	svc, id := newRunTestService(t, engine.URL)

	ctx, cancel := context.WithTimeout(t.Context(), runTestTurnTimeout())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := svc.RunPromptAndWait(ctx, id, PromptRequest{Text: "stuck task", Agent: "build"})
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("turn ended before external abort: %v", err)
	case <-ctx.Done():
		t.Fatal("turn never reached engine")
	}

	// Abort the session directly without cancelling RunPromptAndWait's ctx
	// (simulating user stopping a stuck convoy/scheduled task session).
	svc.AbortSession(id)
	select {
	case err := <-done:
		if !errors.Is(err, ErrTurnAborted) {
			t.Fatalf("RunPromptAndWait err = %v, want ErrTurnAborted", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("RunPromptAndWait did not return after AbortSession")
	}
	if _, err := svc.LastTurnOutcome(id); !errors.Is(err, ErrTurnAborted) {
		t.Fatalf("LastTurnOutcome after abort = %v, want ErrTurnAborted", err)
	}
}

func TestLastTurnOutcomeDetectsAbortedInterruptedAndPrunedTurns(t *testing.T) {
	t.Parallel()
	svc := NewService(t.TempDir(), nil, nil, filepath.Join(t.TempDir(), "sessions"))
	put := func(id string, turns []MessageTurn) {
		t.Helper()
		if err := svc.store.Put(SessionRecord{ID: id, Runtime: string(RuntimeNative), Turns: turns}); err != nil {
			t.Fatal(err)
		}
	}
	uTurn := func(sid string) MessageTurn {
		return MessageTurn{Info: MessageInfo{ID: "msg_u_1", SessionID: sid, Role: "user"}}
	}
	aTurn := func(sid, finish, text string, completed int64) MessageTurn {
		return MessageTurn{
			Info:  MessageInfo{ID: "msg_a_1", SessionID: sid, Role: "assistant", Finish: finish, Time: MessageTime{Created: 1, Completed: completed}},
			Parts: []MessagePart{{ID: "prt_1", SessionID: sid, MessageID: "msg_a_1", Type: "text", Text: text}},
		}
	}

	put("ses_empty", nil)
	if txt, err := svc.LastTurnOutcome("ses_empty"); err != nil || txt != "" {
		t.Fatalf("empty session = (%q, %v), want (\"\", nil)", txt, err)
	}

	put("ses_ok", []MessageTurn{uTurn("ses_ok"), aTurn("ses_ok", "stop", "all good", 10)})
	if txt, err := svc.LastTurnOutcome("ses_ok"); err != nil || txt != "all good" {
		t.Fatalf("completed session = (%q, %v), want (\"all good\", nil)", txt, err)
	}

	put("ses_aborted", []MessageTurn{uTurn("ses_aborted"), aTurn("ses_aborted", "aborted", "halfway", 10)})
	if txt, err := svc.LastTurnOutcome("ses_aborted"); !errors.Is(err, ErrTurnAborted) || txt != "halfway" {
		t.Fatalf("aborted session = (%q, %v), want (\"halfway\", ErrTurnAborted)", txt, err)
	}

	put("ses_interrupted", []MessageTurn{uTurn("ses_interrupted"), aTurn("ses_interrupted", TurnFinishInterrupted, "partial", 10)})
	if _, err := svc.LastTurnOutcome("ses_interrupted"); err == nil {
		t.Fatal("interrupted session must return non-nil error")
	}

	put("ses_tool_calls", []MessageTurn{uTurn("ses_tool_calls"), aTurn("ses_tool_calls", "tool-calls", "running step", 10)})
	if _, err := svc.LastTurnOutcome("ses_tool_calls"); !errors.Is(err, ErrTurnAborted) {
		t.Fatalf("mid-tool-calls session err = %v, want ErrTurnAborted", err)
	}

	put("ses_pruned", []MessageTurn{uTurn("ses_pruned")})
	if _, err := svc.LastTurnOutcome("ses_pruned"); !errors.Is(err, ErrTurnAborted) {
		t.Fatalf("pruned empty assistant session err = %v, want ErrTurnAborted", err)
	}

	// markAbortedTurnOnStore must not corrupt an earlier completed turn when a
	// newer aborted turn never persisted its own user/assistant messages.
	svc.markAbortedTurnOnStore("ses_ok", "msg_u_2", 20, true)
	if txt, err := svc.LastTurnOutcome("ses_ok"); err != nil || txt != "all good" {
		t.Fatalf("earlier completed turn after mismatched userMsgID abort = (%q, %v), want (\"all good\", nil)", txt, err)
	}
}
