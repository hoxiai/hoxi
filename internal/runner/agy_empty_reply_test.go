package runner

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/runner/turnstream"
	"github.com/hoxiai/hoxi/internal/testutil/execstub"
)

func TestRunnerAgyEmptyFinalReplyAutoRetriesAfterToolsAndRecovers(t *testing.T) {
	svc, mux, created, agyDir := setupAgyStartupRetrySession(t, []time.Duration{15 * time.Millisecond, 30 * time.Millisecond})
	countFile := filepath.Join(created.Directory, ".empty_tool_count")
	argsFile := filepath.Join(created.Directory, ".empty_tool_args2")
	stdinFile := filepath.Join(created.Directory, ".empty_tool_stdin2")
	t.Setenv("TEST_COUNT_FILE", countFile)
	t.Setenv("TEST_ARGS2_FILE", argsFile)
	t.Setenv("TEST_STDIN2_FILE", stdinFile)

	script := `#!/bin/sh
input=$(cat)
count=0
if [ -f "$TEST_COUNT_FILE" ]; then
  read -r count < "$TEST_COUNT_FILE"
fi
count=$((count + 1))
printf '%s\n' "$count" > "$TEST_COUNT_FILE"
if [ "$count" -eq 1 ]; then
  printf '%s\n' '{"conversation_id":"conv-empty-tools-1","event":"init","init":{"model":"gemini-4-neon-xhigh","permission_mode":"accept-edits"}}'
  printf '%s\n' '{"conversation_id":"conv-empty-tools-1","event":"step_update","step_update":{"conversation_id":"conv-empty-tools-1","duration_seconds":0.05,"state":"DONE","step_index":1,"step_type":"tool","tool_info":{"name":"run_command","output":"ok\n","parameters":{"CommandLine":"echo ok"}},"tool_name":"run_command"}}'
  printf '%s\n' '{"conversation_id":"conv-empty-tools-1","event":"step_update","step_update":{"conversation_id":"conv-empty-tools-1","state":"ACTIVE","step_index":2,"step_type":"agent_response","thinking_delta":"Analyzing schema...","text_delta":"\n"}}'
  printf '%s\n' '{"conversation_id":"conv-empty-tools-1","event":"step_update","step_update":{"conversation_id":"conv-empty-tools-1","state":"DONE","step_index":2,"step_type":"agent_response","text_delta":"\n"}}'
  printf '%s\n' '{"conversation_id":"conv-empty-tools-1","event":"result","result":{"conversation_id":"conv-empty-tools-1","response":"","status":"DONE"}}'
  exit 0
fi
printf '%s\n' "$@" > "$TEST_ARGS2_FILE"
printf '%s\n' "$input" > "$TEST_STDIN2_FILE"
printf '%s\n' '{"conversation_id":"conv-empty-tools-1","event":"step_update","step_update":{"conversation_id":"conv-empty-tools-1","state":"DONE","step_index":3,"step_type":"agent_response","text_delta":"RECOVERED_PLAN"}}'
printf '%s\n' '{"conversation_id":"conv-empty-tools-1","event":"result","result":{"conversation_id":"conv-empty-tools-1","response":"RECOVERED_PLAN","status":"DONE"}}'
`
	execstub.Write(t, agyDir, "agy", script)

	ch, unsub := svc.Subscribe(created.ID)
	defer unsub()

	recPrompt := httptest.NewRecorder()
	mux.ServeHTTP(recPrompt, httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/"+created.ID+"/prompt", strings.NewReader(`{"text":"design the compute exchange"}`)))
	if recPrompt.Code != http.StatusOK {
		t.Fatalf("prompt failed (%d): %s", recPrompt.Code, recPrompt.Body.String())
	}

	deadline := time.After(5 * time.Second)
	sawRetry := false
	sawError := false
	for {
		select {
		case evt := <-ch:
			if evt.Type == "session.status" {
				if st, ok := evt.Properties["status"].(SessionStatus); ok && st.Type == "retry" && st.Attempt == 1 && st.Message == turnstream.AgyEmptyReplyRetryMessage {
					sawRetry = true
				}
			}
			if evt.Type == "session.error" {
				sawError = true
			}
			if evt.Type == "session.idle" {
				goto done
			}
		case <-deadline:
			t.Fatal("timed out waiting for session.idle after empty-reply recovery")
		}
	}
done:
	if !sawRetry {
		t.Fatal("expected session.status retry event for empty final reply")
	}
	if sawError {
		t.Fatal("did not expect session.error when empty-reply retry succeeded")
	}

	args2, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("expected attempt 2 args file: %v", err)
	}
	if !strings.Contains(string(args2), "conv-empty-tools-1") {
		t.Fatalf("expected retry to resume --conversation conv-empty-tools-1, got:\n%s", string(args2))
	}
	stdin2, err := os.ReadFile(stdinFile)
	if err != nil {
		t.Fatalf("expected attempt 2 stdin file: %v", err)
	}
	if !strings.Contains(string(stdin2), agyEmptyReplyResumePrompt) {
		t.Fatalf("expected retry stdin to carry empty-reply resume prompt, got:\n%s", string(stdin2))
	}

	time.Sleep(30 * time.Millisecond)
	recStored, ok := svc.store.Get(created.ID)
	if !ok || len(recStored.Turns) < 2 {
		t.Fatalf("expected stored turns, got %+v", recStored)
	}
	asst := recStored.Turns[len(recStored.Turns)-1]
	if asst.Info.Error != nil || asst.Info.Finish != "stop" {
		t.Fatalf("expected clean stop assistant turn, got finish=%q err=%+v", asst.Info.Finish, asst.Info.Error)
	}
	var hasTool bool
	var texts []string
	for _, p := range asst.Parts {
		if p.Type == "tool" && p.State != nil && p.State.Status == "completed" {
			hasTool = true
		}
		if p.Type == "text" && p.Text != "" {
			texts = append(texts, p.Text)
		}
	}
	if !hasTool {
		t.Fatalf("expected completed tool part preserved across retry, got %+v", asst.Parts)
	}
	if got := strings.Join(texts, ""); got != "RECOVERED_PLAN" {
		t.Fatalf("expected only RECOVERED_PLAN with whitespace part cleared, got %q", got)
	}
}

func TestRunnerAgyEmptyFinalReplyAutoRetriesWithoutToolsAndRecovers(t *testing.T) {
	svc, mux, created, agyDir := setupAgyStartupRetrySession(t, []time.Duration{15 * time.Millisecond})
	countFile := filepath.Join(created.Directory, ".empty_notool_count")
	stdinFile := filepath.Join(created.Directory, ".empty_notool_stdin2")
	t.Setenv("TEST_COUNT_FILE", countFile)
	t.Setenv("TEST_STDIN2_FILE", stdinFile)

	script := `#!/bin/sh
input=$(cat)
count=0
if [ -f "$TEST_COUNT_FILE" ]; then
  read -r count < "$TEST_COUNT_FILE"
fi
count=$((count + 1))
printf '%s\n' "$count" > "$TEST_COUNT_FILE"
if [ "$count" -eq 1 ]; then
  printf '%s\n' '{"conversation_id":"conv-empty-fresh-1","event":"init","init":{"model":"gemini-4-neon-xhigh","permission_mode":"accept-edits"}}'
  printf '%s\n' '{"conversation_id":"conv-empty-fresh-1","event":"step_update","step_update":{"conversation_id":"conv-empty-fresh-1","state":"DONE","step_index":1,"step_type":"agent_response","thinking_delta":"Silent thoughts","text_delta":"\n"}}'
  printf '%s\n' '{"conversation_id":"conv-empty-fresh-1","event":"result","result":{"conversation_id":"conv-empty-fresh-1","response":"","status":"DONE"}}'
  exit 0
fi
printf '%s\n' "$input" > "$TEST_STDIN2_FILE"
printf '%s\n' '{"conversation_id":"conv-empty-fresh-2","event":"step_update","step_update":{"conversation_id":"conv-empty-fresh-2","state":"DONE","step_index":1,"step_type":"agent_response","text_delta":"FRESH_ANSWER"}}'
printf '%s\n' '{"conversation_id":"conv-empty-fresh-2","event":"result","result":{"conversation_id":"conv-empty-fresh-2","response":"FRESH_ANSWER","status":"DONE"}}'
`
	execstub.Write(t, agyDir, "agy", script)

	ch, unsub := svc.Subscribe(created.ID)
	defer unsub()

	recPrompt := httptest.NewRecorder()
	mux.ServeHTTP(recPrompt, httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/"+created.ID+"/prompt", strings.NewReader(`{"text":"original question"}`)))
	if recPrompt.Code != http.StatusOK {
		t.Fatalf("prompt failed (%d): %s", recPrompt.Code, recPrompt.Body.String())
	}

	sawRetry, sessionErr := waitForTurnTerminalEvents(t, ch)
	if !sawRetry || sessionErr != nil {
		t.Fatalf("expected retry without error, got sawRetry=%v sessionErr=%+v", sawRetry, sessionErr)
	}
	stdin2, err := os.ReadFile(stdinFile)
	if err != nil {
		t.Fatalf("expected attempt 2 stdin file: %v", err)
	}
	if !strings.Contains(string(stdin2), "original question") {
		t.Fatalf("expected no-tool retry to resend original prompt, got:\n%s", string(stdin2))
	}

	time.Sleep(30 * time.Millisecond)
	recStored, _ := svc.store.Get(created.ID)
	asst := recStored.Turns[len(recStored.Turns)-1]
	var texts []string
	for _, p := range asst.Parts {
		if p.Type == "text" && p.Text != "" {
			texts = append(texts, p.Text)
		}
	}
	if got := strings.Join(texts, ""); got != "FRESH_ANSWER" {
		t.Fatalf("expected FRESH_ANSWER, got %q", got)
	}
}

func TestRunnerAgyEmptyFinalReplyExhaustedSurfacesNonReplayableError(t *testing.T) {
	svc, mux, created, agyDir := setupAgyStartupRetrySession(t, []time.Duration{10 * time.Millisecond, 20 * time.Millisecond})
	countFile := filepath.Join(created.Directory, ".empty_exhaust_count")
	t.Setenv("TEST_COUNT_FILE", countFile)

	script := `#!/bin/sh
cat >/dev/null
count=0
if [ -f "$TEST_COUNT_FILE" ]; then
  read -r count < "$TEST_COUNT_FILE"
fi
count=$((count + 1))
printf '%s\n' "$count" > "$TEST_COUNT_FILE"
printf '%s\n' '{"conversation_id":"conv-empty-exhaust","event":"init","init":{"model":"gemini-4-neon-xhigh","permission_mode":"accept-edits"}}'
printf '%s\n' '{"conversation_id":"conv-empty-exhaust","event":"step_update","step_update":{"conversation_id":"conv-empty-exhaust","state":"DONE","step_index":1,"step_type":"tool","tool_info":{"name":"read_file","output":"ok"},"tool_name":"read_file"}}'
printf '%s\n' '{"conversation_id":"conv-empty-exhaust","event":"step_update","step_update":{"conversation_id":"conv-empty-exhaust","state":"DONE","step_index":2,"step_type":"agent_response","thinking_delta":"Still silent","text_delta":"\n\n"}}'
printf '%s\n' '{"conversation_id":"conv-empty-exhaust","event":"result","result":{"conversation_id":"conv-empty-exhaust","response":"","status":"DONE"}}'
`
	execstub.Write(t, agyDir, "agy", script)

	ch, unsub := svc.Subscribe(created.ID)
	defer unsub()

	recPrompt := httptest.NewRecorder()
	mux.ServeHTTP(recPrompt, httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/"+created.ID+"/prompt", strings.NewReader(`{"text":"hello"}`)))
	if recPrompt.Code != http.StatusOK {
		t.Fatalf("prompt failed (%d): %s", recPrompt.Code, recPrompt.Body.String())
	}

	deadline := time.After(5 * time.Second)
	var sawRetry, sawSessionIdle, sawIdleStatus bool
	var sessionErr *MessageError
	for !sawIdleStatus {
		select {
		case evt := <-ch:
			switch evt.Type {
			case "session.status":
				if st, ok := evt.Properties["status"].(SessionStatus); ok {
					if st.Type == "retry" {
						sawRetry = true
					} else if st.Type == "idle" {
						sawIdleStatus = true
					}
				}
			case "session.error":
				if me, ok := evt.Properties["error"].(*MessageError); ok {
					sessionErr = me
				}
			case "session.idle":
				sawSessionIdle = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for exhausted empty-reply error")
		}
	}

	if !sawRetry {
		t.Fatal("expected one automatic retry before surfacing error")
	}
	if sawSessionIdle {
		t.Fatal("exhausted empty reply must emit session.error, not silent session.idle")
	}
	if sessionErr == nil || sessionErr.Data == nil {
		t.Fatalf("expected session.error with data, got %+v", sessionErr)
	}
	if sessionErr.Data.Kind != "no_turn_replay" || sessionErr.Data.IsRetryable || sessionErr.Data.CLICanFallback {
		t.Fatalf("expected non-replayable no_turn_replay error, got %+v", sessionErr.Data)
	}
	if !strings.Contains(sessionErr.Data.Message, "after retry") {
		t.Fatalf("expected after-retry message, got %q", sessionErr.Data.Message)
	}

	countBytes, err := os.ReadFile(countFile)
	if err != nil {
		t.Fatalf("expected attempt count file: %v", err)
	}
	if got := strings.TrimSpace(string(countBytes)); got != "2" {
		t.Fatalf("expected exactly 2 attempts (initial + 1 retry), got %q", got)
	}
}

func TestRunnerAgySubagentEmptyFinalReplyDoesNotRetry(t *testing.T) {
	svc, _, created, agyDir := setupAgyStartupRetrySession(t, []time.Duration{10 * time.Millisecond})
	countFile := filepath.Join(created.Directory, ".empty_subagent_count")
	t.Setenv("TEST_COUNT_FILE", countFile)

	script := `#!/bin/sh
cat >/dev/null
count=0
if [ -f "$TEST_COUNT_FILE" ]; then
  read -r count < "$TEST_COUNT_FILE"
fi
count=$((count + 1))
printf '%s\n' "$count" > "$TEST_COUNT_FILE"
printf '%s\n' '{"conversation_id":"conv-sub-1","event":"step_update","step_update":{"conversation_id":"conv-sub-1","state":"DONE","step_index":1,"step_type":"tool","tool_info":{"name":"send_message","output":"sent"},"tool_name":"send_message"}}'
printf '%s\n' '{"conversation_id":"conv-sub-1","event":"result","result":{"conversation_id":"conv-sub-1","response":"","status":"DONE"}}'
`
	execstub.Write(t, agyDir, "agy", script)

	subRec := SessionRecord{
		ID:           "ses_agy_sub_silent",
		ParentID:     created.ID,
		Subagent:     true,
		Runtime:      string(RuntimeAntigravity),
		ProviderID:   "antigravity",
		ModelID:      "gemini-4-neon-xhigh",
		ProjectDir:   created.Directory,
		WorktreePath: created.Directory,
		Title:        "Silent Subagent",
	}
	if err := svc.store.Put(subRec); err != nil {
		t.Fatal(err)
	}

	ch, unsub := svc.Subscribe(subRec.ID)
	defer unsub()

	userInfo := MessageInfo{ID: "msg_u_sub", SessionID: subRec.ID, Role: "user", Time: MessageTime{Created: time.Now().UnixMilli()}}
	userParts := []MessagePart{{ID: "prt_u_sub", SessionID: subRec.ID, MessageID: userInfo.ID, Type: "text", Text: "report back"}}
	if err := svc.startTurnProcess(subRec, filepath.Join(agyDir, "agy"), "build", subRec.ModelID, "", "report back", userInfo, userParts, userParts, "msg_a_sub"); err != nil {
		t.Fatalf("startTurnProcess failed: %v", err)
	}

	sawRetry, sessionErr := waitForTurnTerminalEvents(t, ch)
	if sawRetry || sessionErr != nil {
		t.Fatalf("subagent empty final reply must complete cleanly without retry or error, got sawRetry=%v err=%+v", sawRetry, sessionErr)
	}
	countBytes, err := os.ReadFile(countFile)
	if err != nil {
		t.Fatalf("expected attempt count file: %v", err)
	}
	if got := strings.TrimSpace(string(countBytes)); got != "1" {
		t.Fatalf("expected subagent to run once without retry, got %q", got)
	}
}
