package runner

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/statusbar"
	"github.com/hoxiai/hoxi/internal/testutil/execstub"
	"github.com/hoxiai/hoxi/internal/worktree"
)

func TestAgyConversationStartErrorClassification(t *testing.T) {
	t.Parallel()
	positive := []string{
		"failed to start conversation: backend returned an empty conversation id",
		"error: failed to start conversation: backend returned an empty conversation id",
		"Failed to Start Conversation: empty conversation id",
	}
	for _, msg := range positive {
		if !isAgyConversationStartError(msg) {
			t.Fatalf("expected %q to match isAgyConversationStartError", msg)
		}
		classified := newClassifiedMessageError("RunnerError", msg, 0)
		if classified == nil || classified.Data == nil {
			t.Fatalf("expected classified error for %q", msg)
		}
		if classified.Data.Kind != "server" || !classified.Data.IsRetryable {
			t.Fatalf("expected %q classified as retryable server fault, got %+v", msg, classified.Data)
		}
	}

	negative := []string{
		"",
		"interrupted",
		"HTTP 401: Unauthorized",
		"failed to start conversation: unauthorized",
		"failed to start conversation: insufficient_quota",
		"model_not_found: gemini-4-neon-high",
		"status 429: Too Many Requests",
	}
	for _, msg := range negative {
		if isAgyConversationStartError(msg) {
			t.Fatalf("did not expect %q to match isAgyConversationStartError", msg)
		}
	}
}

func setupAgyStartupRetrySession(t *testing.T, delays []time.Duration) (*Service, *http.ServeMux, SessionInfo, string) {
	t.Helper()
	repoDir := initTestGitRepo(t)
	storePath := filepath.Join(t.TempDir(), "runner-sessions.json")
	tracker := statusbar.NewTracker()
	wtMgr := worktree.NewManager(repoDir)
	svc := NewService(repoDir, wtMgr, tracker, storePath)
	svc.turnRetryDelays = delays
	t.Cleanup(svc.CloseAll)

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	createBody, _ := json.Marshal(map[string]string{
		"runtime":     "antigravity",
		"title":       "Agy Startup Retry Test",
		"modelID":     "gemini-4-neon-high",
		"directory":   repoDir,
		"sandboxMode": "worktree",
	})
	recCreate := httptest.NewRecorder()
	mux.ServeHTTP(recCreate, httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions", bytes.NewReader(createBody)))
	if recCreate.Code != http.StatusOK {
		t.Fatalf("create session failed (%d): %s", recCreate.Code, recCreate.Body.String())
	}
	var created SessionInfo
	if err := json.Unmarshal(recCreate.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}

	binRoot := t.TempDir()
	agyDir := filepath.Join(binRoot, "bin")
	if err := os.MkdirAll(agyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GEMINI_HOME", binRoot)
	t.Setenv("PATH", agyDir+string(os.PathListSeparator)+"/usr/bin:/bin")
	return svc, mux, created, agyDir
}

func waitForTurnTerminalEvents(t *testing.T, ch <-chan SSEEvent) (sawRetry bool, sessionErr *MessageError) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case evt := <-ch:
			switch evt.Type {
			case "session.status":
				if st, ok := evt.Properties["status"].(SessionStatus); ok {
					if st.Type == "retry" {
						sawRetry = true
					} else if st.Type == "idle" && sessionErr != nil {
						return sawRetry, sessionErr
					}
				}
			case "session.error":
				if me, ok := evt.Properties["error"].(*MessageError); ok {
					sessionErr = me
				}
			case "session.idle":
				return sawRetry, sessionErr
			}
		case <-deadline:
			t.Fatal("timed out waiting for turn completion")
		}
	}
}

func TestRunnerAgyEmptyConversationIDRetriesNewSession(t *testing.T) {
	svc, mux, created, agyDir := setupAgyStartupRetrySession(t, []time.Duration{10 * time.Millisecond, 20 * time.Millisecond})
	countFile := filepath.Join(created.Directory, ".agy_empty_new_count")
	t.Setenv("TEST_COUNT_FILE", countFile)

	script := `#!/bin/sh
cat >/dev/null
count=0
if [ -f "$TEST_COUNT_FILE" ]; then
  read -r count < "$TEST_COUNT_FILE"
fi
count=$((count + 1))
printf '%s\n' "$count" > "$TEST_COUNT_FILE"
if [ "$count" -eq 1 ]; then
  printf '%s\n' '{"event":"result","result":{"conversation_id":"","status":"ERROR","error":"failed to start conversation: backend returned an empty conversation id"}}'
  exit 0
fi
printf '%s\n' '{"conversation_id":"conv-fresh-ok","event":"init","init":{"model":"gemini-4-neon-high","permission_mode":"accept-edits"}}'
printf '%s\n' '{"conversation_id":"conv-fresh-ok","event":"step_update","step_update":{"conversation_id":"conv-fresh-ok","state":"ACTIVE","step_index":1,"step_type":"agent_response","text_delta":"STARTED_OK"}}'
printf '%s\n' '{"conversation_id":"conv-fresh-ok","event":"result","result":{"conversation_id":"conv-fresh-ok","response":"STARTED_OK","status":"SUCCESS"}}'
`
	execstub.Write(t, agyDir, "agy", script)

	ch, unsub := svc.Subscribe(created.ID)
	defer unsub()

	recPrompt := httptest.NewRecorder()
	mux.ServeHTTP(recPrompt, httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/"+created.ID+"/prompt", strings.NewReader(`{"text":"hello"}`)))
	if recPrompt.Code != http.StatusOK {
		t.Fatalf("prompt failed (%d): %s", recPrompt.Code, recPrompt.Body.String())
	}
	sawRetry, sessionErr := waitForTurnTerminalEvents(t, ch)
	if !sawRetry {
		t.Fatal("expected session.status retry before recovery")
	}
	if sessionErr != nil {
		t.Fatalf("did not expect session.error when startup retry recovered, got %+v", sessionErr)
	}
	time.Sleep(30 * time.Millisecond)
	rec, ok := svc.store.Get(created.ID)
	if !ok || rec.ExternalID != "conv-fresh-ok" {
		t.Fatalf("expected ExternalID conv-fresh-ok, got %+v", rec.ExternalID)
	}
	last := rec.Turns[len(rec.Turns)-1]
	if last.Info.Error != nil {
		t.Fatalf("expected clean assistant turn without error, got %+v", last.Info.Error)
	}
}

func TestRunnerAgyEmptyConversationIDRetriesResumedSessionPreservingHandle(t *testing.T) {
	svc, mux, created, agyDir := setupAgyStartupRetrySession(t, []time.Duration{10 * time.Millisecond, 20 * time.Millisecond})
	_, _, _ = svc.store.Update(created.ID, func(r *SessionRecord) {
		r.ExternalID = "conv-warm-1"
		r.Turns = []MessageTurn{
			{Info: MessageInfo{ID: "msg_u_1", SessionID: created.ID, Role: "user"}, Parts: []MessagePart{{ID: "prt_u_1", Type: "text", Text: "Turn 1"}}},
			{Info: MessageInfo{ID: "msg_a_1", SessionID: created.ID, Role: "assistant"}, Parts: []MessagePart{{ID: "prt_a_1", Type: "text", Text: "Reply 1"}}},
		}
	})

	logFile := filepath.Join(created.Directory, ".agy_warm_invocations")
	countFile := filepath.Join(created.Directory, ".agy_warm_count")
	t.Setenv("TEST_LOG_FILE", logFile)
	t.Setenv("TEST_COUNT_FILE", countFile)

	script := `#!/bin/sh
cat >/dev/null
printf '%s\n' "$*" >> "$TEST_LOG_FILE"
count=0
if [ -f "$TEST_COUNT_FILE" ]; then
  read -r count < "$TEST_COUNT_FILE"
fi
count=$((count + 1))
printf '%s\n' "$count" > "$TEST_COUNT_FILE"
if [ "$count" -eq 1 ]; then
  printf '%s\n' '{"event":"result","result":{"conversation_id":"","status":"ERROR","error":"failed to start conversation: backend returned an empty conversation id"}}'
  exit 0
fi
printf '%s\n' '{"conversation_id":"conv-warm-1","event":"init","init":{"model":"gemini-4-neon-high","permission_mode":"accept-edits"}}'
printf '%s\n' '{"conversation_id":"conv-warm-1","event":"step_update","step_update":{"conversation_id":"conv-warm-1","state":"ACTIVE","step_index":2,"step_type":"agent_response","text_delta":"WARM_RECOVERED"}}'
printf '%s\n' '{"conversation_id":"conv-warm-1","event":"result","result":{"conversation_id":"conv-warm-1","response":"WARM_RECOVERED","status":"SUCCESS"}}'
`
	execstub.Write(t, agyDir, "agy", script)

	ch, unsub := svc.Subscribe(created.ID)
	defer unsub()

	recPrompt := httptest.NewRecorder()
	mux.ServeHTTP(recPrompt, httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/"+created.ID+"/prompt", strings.NewReader(`{"text":"Turn 2"}`)))
	if recPrompt.Code != http.StatusOK {
		t.Fatalf("prompt failed (%d): %s", recPrompt.Code, recPrompt.Body.String())
	}
	sawRetry, sessionErr := waitForTurnTerminalEvents(t, ch)
	if !sawRetry || sessionErr != nil {
		t.Fatalf("expected transient retry recovery without error, sawRetry=%v err=%+v", sawRetry, sessionErr)
	}
	rawLog, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawLog)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 invocations, got %d:\n%s", len(lines), string(rawLog))
	}
	if !strings.Contains(lines[1], "--conversation conv-warm-1") {
		t.Fatalf("expected Stage 1 retry to preserve --conversation conv-warm-1, got: %s", lines[1])
	}
	time.Sleep(30 * time.Millisecond)
	rec, _ := svc.store.Get(created.ID)
	if rec.ExternalID != "conv-warm-1" {
		t.Fatalf("expected ExternalID preserved as conv-warm-1, got %q", rec.ExternalID)
	}
}

func TestRunnerAgyEmptyConversationIDPersistentResumeFallsBackToFresh(t *testing.T) {
	svc, mux, created, agyDir := setupAgyStartupRetrySession(t, []time.Duration{5 * time.Millisecond, 5 * time.Millisecond, 5 * time.Millisecond})
	_, _, _ = svc.store.Update(created.ID, func(r *SessionRecord) {
		r.ExternalID = "conv-broken-1"
		r.Turns = []MessageTurn{
			{Info: MessageInfo{ID: "msg_u_1", SessionID: created.ID, Role: "user"}, Parts: []MessagePart{{ID: "prt_u_1", Type: "text", Text: "Remember CODEWORD-NEON-77"}}},
			{Info: MessageInfo{ID: "msg_a_1", SessionID: created.ID, Role: "assistant"}, Parts: []MessagePart{{ID: "prt_a_1", Type: "text", Text: "Saved CODEWORD-NEON-77."}}},
		}
	})

	logFile := filepath.Join(created.Directory, ".agy_fallback_invocations")
	t.Setenv("TEST_LOG_FILE", logFile)

	script := `#!/bin/sh
stdin_payload="$(cat)"
printf 'ARGS:%s|STDIN:%s\n' "$*" "$stdin_payload" >> "$TEST_LOG_FILE"
for arg in "$@"; do
  if [ "$arg" = "--conversation" ]; then
    printf '%s\n' '{"event":"result","result":{"conversation_id":"","status":"ERROR","error":"failed to start conversation: backend returned an empty conversation id"}}'
    exit 0
  fi
done
printf '%s\n' '{"conversation_id":"conv-healed-99","event":"init","init":{"model":"gemini-4-neon-high","permission_mode":"accept-edits"}}'
printf '%s\n' '{"conversation_id":"conv-healed-99","event":"step_update","step_update":{"conversation_id":"conv-healed-99","state":"ACTIVE","step_index":1,"step_type":"agent_response","text_delta":"FRESH_RECOVERED"}}'
printf '%s\n' '{"conversation_id":"conv-healed-99","event":"result","result":{"conversation_id":"conv-healed-99","response":"FRESH_RECOVERED","status":"SUCCESS"}}'
`
	execstub.Write(t, agyDir, "agy", script)

	ch, unsub := svc.Subscribe(created.ID)
	defer unsub()

	recPrompt := httptest.NewRecorder()
	mux.ServeHTTP(recPrompt, httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/"+created.ID+"/prompt", strings.NewReader(`{"text":"Continue"}`)))
	if recPrompt.Code != http.StatusOK {
		t.Fatalf("prompt failed (%d): %s", recPrompt.Code, recPrompt.Body.String())
	}
	sawRetry, sessionErr := waitForTurnTerminalEvents(t, ch)
	if !sawRetry || sessionErr != nil {
		t.Fatalf("expected recovery via fresh fallback without error, sawRetry=%v err=%+v", sawRetry, sessionErr)
	}
	rawLog, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawLog)), "\n")
	// 1 initial + 2 capped Stage-1 retries with --conversation + 1 Stage-2 fresh fallback = 4 invocations.
	if len(lines) != 4 {
		t.Fatalf("expected 4 invocations (3 resume + 1 fresh fallback), got %d:\n%s", len(lines), string(rawLog))
	}
	for i := 0; i < 3; i++ {
		if !strings.Contains(lines[i], "--conversation conv-broken-1") {
			t.Fatalf("expected attempt %d to keep --conversation conv-broken-1, got: %s", i+1, lines[i])
		}
	}
	if strings.Contains(lines[3], "--conversation") {
		t.Fatalf("expected final fallback attempt to omit --conversation, got: %s", lines[3])
	}
	if !strings.Contains(lines[3], "CODEWORD-NEON-77") {
		t.Fatalf("expected final fallback stdin to replay prior history CODEWORD-NEON-77, got: %s", lines[3])
	}
	time.Sleep(30 * time.Millisecond)
	rec, _ := svc.store.Get(created.ID)
	if rec.ExternalID != "conv-healed-99" {
		t.Fatalf("expected ExternalID updated to conv-healed-99, got %q", rec.ExternalID)
	}
}

func TestRunnerAgyEmptyConversationIDSystemicFailurePreservesExternalIDAndClassifiesServer(t *testing.T) {
	svc, mux, created, agyDir := setupAgyStartupRetrySession(t, []time.Duration{5 * time.Millisecond, 5 * time.Millisecond, 5 * time.Millisecond})
	_, _, _ = svc.store.Update(created.ID, func(r *SessionRecord) {
		r.ExternalID = "conv-valid-1"
	})
	logFile := filepath.Join(created.Directory, ".agy_systemic_invocations")
	t.Setenv("TEST_LOG_FILE", logFile)

	script := `#!/bin/sh
cat >/dev/null
printf '%s\n' "$*" >> "$TEST_LOG_FILE"
printf '%s\n' '{"event":"result","result":{"conversation_id":"","status":"ERROR","error":"failed to start conversation: backend returned an empty conversation id"}}'
exit 0
`
	execstub.Write(t, agyDir, "agy", script)

	ch, unsub := svc.Subscribe(created.ID)
	defer unsub()

	recPrompt := httptest.NewRecorder()
	mux.ServeHTTP(recPrompt, httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/"+created.ID+"/prompt", strings.NewReader(`{"text":"Still failing"}`)))
	if recPrompt.Code != http.StatusOK {
		t.Fatalf("prompt failed (%d): %s", recPrompt.Code, recPrompt.Body.String())
	}
	sawRetry, sessionErr := waitForTurnTerminalEvents(t, ch)
	if !sawRetry {
		t.Fatal("expected Stage-1 retries before giving up")
	}
	if sessionErr == nil || sessionErr.Data == nil {
		t.Fatalf("expected terminal RunnerError after exhausting retries, got %+v", sessionErr)
	}
	if sessionErr.Name != "RunnerError" || sessionErr.Data.Kind != "server" || !sessionErr.Data.IsRetryable {
		t.Fatalf("expected RunnerError classified as retryable server fault, got %+v / %+v", sessionErr, sessionErr.Data)
	}
	rawLog, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawLog)), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected bounded 4 invocations (3 resume + 1 fresh), got %d:\n%s", len(lines), string(rawLog))
	}
	time.Sleep(30 * time.Millisecond)
	rec, _ := svc.store.Get(created.ID)
	if rec.ExternalID != "conv-valid-1" {
		t.Fatalf("expected systemic failure not to clobber existing ExternalID conv-valid-1, got %q", rec.ExternalID)
	}
}

func TestRunnerAgyNonStartupErrorNeverDropsExternalID(t *testing.T) {
	svc, mux, created, agyDir := setupAgyStartupRetrySession(t, []time.Duration{5 * time.Millisecond, 5 * time.Millisecond})
	_, _, _ = svc.store.Update(created.ID, func(r *SessionRecord) {
		r.ExternalID = "conv-keep-1"
	})
	logFile := filepath.Join(created.Directory, ".agy_auth_invocations")
	t.Setenv("TEST_LOG_FILE", logFile)

	script := `#!/bin/sh
cat >/dev/null
printf '%s\n' "$*" >> "$TEST_LOG_FILE"
printf '%s\n' '{"event":"result","result":{"conversation_id":"conv-keep-1","status":"ERROR","error":"HTTP 401: Unauthorized"}}'
exit 0
`
	execstub.Write(t, agyDir, "agy", script)

	ch, unsub := svc.Subscribe(created.ID)
	defer unsub()

	recPrompt := httptest.NewRecorder()
	mux.ServeHTTP(recPrompt, httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/"+created.ID+"/prompt", strings.NewReader(`{"text":"Auth error test"}`)))
	if recPrompt.Code != http.StatusOK {
		t.Fatalf("prompt failed (%d): %s", recPrompt.Code, recPrompt.Body.String())
	}
	sawRetry, sessionErr := waitForTurnTerminalEvents(t, ch)
	if sawRetry {
		t.Fatal("did not expect retries for 401 auth error")
	}
	if sessionErr == nil || sessionErr.Data == nil || sessionErr.Data.Kind != "auth" {
		t.Fatalf("expected auth RunnerError, got %+v", sessionErr)
	}
	rawLog, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawLog)), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected exactly 1 invocation without fresh fallback on auth error, got %d:\n%s", len(lines), string(rawLog))
	}
	time.Sleep(30 * time.Millisecond)
	rec, _ := svc.store.Get(created.ID)
	if rec.ExternalID != "conv-keep-1" {
		t.Fatalf("expected ExternalID preserved as conv-keep-1, got %q", rec.ExternalID)
	}
}
