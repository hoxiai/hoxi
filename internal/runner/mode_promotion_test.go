package runner

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/llm"
)

func TestClassifyNativeAgentFailureRetainsRedactedUpstreamDetails(t *testing.T) {
	streamErr := &llm.StreamHTTPError{
		StatusCode: 429,
		RetryAfter: 9 * time.Second,
		Message:    "upstream rate limit exceeded",
		Upstream: &llm.UpstreamResponseDetails{
			StatusCode: 429,
			Protocol:   llm.ProtocolAnthropic,
			Endpoint:   "https://gateway.example.invalid/v1/messages",
			RequestID:  "req_9911",
			LatencyMs:  215,
			Headers: map[string]string{
				"x-request-id": "req_9911",
				"retry-after":  "9",
			},
			BodySnippet: `{"error":{"message":"rate limit"}}`,
		},
	}

	msgErr := classifyNativeAgentFailureError(fmt.Errorf("stream failed: %w", streamErr), false)
	if msgErr == nil || msgErr.Data == nil {
		t.Fatalf("expected classified MessageErrorData")
	}
	if msgErr.Data.StatusCode != 429 || msgErr.Data.RetryAfterMs != 9000 {
		t.Fatalf("expected status 429 and retryAfterMs 9000, got status=%d retry=%d", msgErr.Data.StatusCode, msgErr.Data.RetryAfterMs)
	}
	if msgErr.Data.Upstream == nil || msgErr.Data.Upstream.RequestID != "req_9911" {
		t.Fatalf("expected Upstream.RequestID req_9911, got %+v", msgErr.Data.Upstream)
	}

	mutatingErr := classifyNativeAgentFailureError(streamErr, true)
	if mutatingErr.Data.IsRetryable || mutatingErr.Data.Kind != ToolOutcomeUnknown {
		t.Fatalf("expected mutating side effect to disable retryability and mark outcome_unknown, got %+v", mutatingErr.Data)
	}
}

type nonReplayableNativeError struct{}

func (nonReplayableNativeError) Error() string {
	return "model returned no reply text or tool calls after retry"
}
func (nonReplayableNativeError) NoTurnReplay() {}

type nonReplayableDisconnect struct{ error }

func (nonReplayableDisconnect) NoTurnReplay() {}

func TestNativeRecoveryDisconnectDoesNotReopenWholeTurn(t *testing.T) {
	svc := NewService(t.TempDir(), nil, nil, t.TempDir())
	defer svc.CloseAll()
	cause := fmt.Errorf("retry after empty model reply failed: unexpected EOF: model stream ended before terminal frame")
	if !isIncompleteNativeStreamErr(cause) {
		t.Fatal("fixture must match the incomplete-stream detector")
	}
	finish, got := svc.classifyNativeTurnFailure("ses_empty", "msg_empty", nonReplayableDisconnect{cause}, nil)
	if finish != "error" || got.Data.IsRetryable || got.Data.Kind != "no_turn_replay" || got.Data.Message != cause.Error() {
		t.Fatalf("retry failure must remain terminal: finish=%q data=%+v", finish, got.Data)
	}
}

func TestClassifyNativeAgentFailureBlocksWholeTurnReplay(t *testing.T) {
	err := fmt.Errorf("native engine: %w", nonReplayableNativeError{})
	for _, tc := range []struct {
		sideEffect bool
		kind       string
	}{
		{false, "no_turn_replay"},
		{true, ToolOutcomeUnknown},
	} {
		got := classifyNativeAgentFailureError(err, tc.sideEffect)
		if got.Data.IsRetryable || got.Data.Kind != tc.kind || got.Data.Message != err.Error() {
			t.Fatalf("sideEffect=%v: got %+v, want visible non-replayable %q", tc.sideEffect, got.Data, tc.kind)
		}
	}
}

func TestApplyNativeModePromotionUpdatesStoreAndTranslator(t *testing.T) {
	workDir := t.TempDir()
	svc := NewService(workDir, nil, nil, t.TempDir())
	rec := SessionRecord{
		ID:           "ses_nat_promo_1",
		Runtime:      string(RuntimeNative),
		Mode:         "plan",
		ProjectDir:   workDir,
		WorktreePath: workDir,
		CreatedAt:    100,
		UpdatedAt:    100,
	}
	if err := svc.store.Put(rec); err != nil {
		t.Fatalf("store.Put: %v", err)
	}
	tr := NewTurnTranslator(rec.ID, string(RuntimeNative), "msg_a_1", "msg_u_1", "openai", "gpt-5", "plan", "")
	svc.applyNativeModePromotion(rec.ID, "build", tr)

	got, ok := svc.store.Meta(rec.ID)
	if !ok || got.Mode != "build" {
		t.Fatalf("expected persisted session Mode='build', got ok=%v mode=%q", ok, got.Mode)
	}
	if tr.MsgInfo.Mode != "build" || tr.MsgInfo.Agent != "build" {
		t.Fatalf("expected translator Mode/Agent='build', got mode=%q agent=%q", tr.MsgInfo.Mode, tr.MsgInfo.Agent)
	}
}

func TestNativeTurnPersistsUpstreamCancellationAsFailure(t *testing.T) {
	ws := t.TempDir()
	svc := NewService(ws, nil, nil, filepath.Join(t.TempDir(), "sessions"))
	defer svc.CloseAll()
	rec := SessionRecord{
		ID:           "ses_nat_upstream_canceled",
		Runtime:      string(RuntimeNative),
		ProviderID:   "test-provider",
		ModelID:      "test-model",
		ProjectDir:   ws,
		WorktreePath: ws,
	}
	if err := svc.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	streamErr := &llm.StreamHTTPError{
		StatusCode: 499,
		Message:    "Request was canceled by the client",
		Upstream:   &llm.UpstreamResponseDetails{StatusCode: 499, RequestID: "req_canceled"},
	}
	svc.SetNativeEngine(&scriptedNativeEngine{runFn: func(context.Context, NativeTurnRequest) error {
		return fmt.Errorf("stream failed: %w", streamErr)
	}})
	ch, unsubscribe := svc.Subscribe(rec.ID)
	defer unsubscribe()
	user := MessageInfo{ID: "msg_u_499", SessionID: rec.ID, Role: "user", Time: MessageTime{Created: time.Now().UnixMilli()}}
	parts := []MessagePart{{ID: "prt_u_499", SessionID: rec.ID, MessageID: user.ID, Type: "text", Text: "continue"}}
	if err := svc.startNativeTurn(rec, "build", rec.ModelID, "", "", "continue", user, parts, "msg_a_499"); err != nil {
		t.Fatal(err)
	}
	terminalEvents := make(map[string]int64)
	deadline := time.After(3 * time.Second)
	for len(terminalEvents) < 2 {
		select {
		case evt := <-ch:
			if evt.Type == "session.error" || (evt.Type == "session.status" && evt.Properties["status"] == (SessionStatus{Type: "idle"})) {
				startedAt, _ := evt.Properties["turnStartedAt"].(int64)
				terminalEvents[evt.Type] = startedAt
			}
		case <-deadline:
			t.Fatal("timed out waiting for the error and idle events")
		}
	}

	stored, ok := svc.store.Get(rec.ID)
	if !ok || len(stored.Turns) != 2 {
		t.Fatalf("empty assistant failure must be kept in history, got %+v", stored.Turns)
	}
	info := stored.Turns[1].Info
	if info.Finish != "error" || info.Error == nil || info.Error.Data == nil {
		t.Fatalf("expected a completed error turn, got %+v", info)
	}
	if info.Time.Created <= 0 || terminalEvents["session.error"] != info.Time.Created || terminalEvents["session.status"] != info.Time.Created {
		t.Fatalf("terminal events must identify the failed dispatch, got %+v for %+v", terminalEvents, info.Time)
	}
	if data := info.Error.Data; data.Kind != "upstream_canceled" || data.StatusCode != 499 || data.IsRetryable ||
		data.Upstream == nil || data.Upstream.RequestID != "req_canceled" {
		t.Fatalf("expected a visible 499 with upstream details and no automatic retry, got %+v", data)
	}
	if data := classifyNativeAgentFailureError(streamErr, true).Data; data.Kind != ToolOutcomeUnknown || data.IsRetryable {
		t.Fatalf("the side-effect guard must take priority over upstream cancellation, got %+v", data)
	}
}
