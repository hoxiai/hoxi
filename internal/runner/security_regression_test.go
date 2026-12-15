package runner

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNativePermissionHookRejectsUnknownNonReadToolAndSecondaryProtectedPath(t *testing.T) {
	t.Parallel()
	repo := initTestGitRepo(t)
	svc := NewService(repo, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeAuto})

	info, _, err := svc.CreateSession(CreateSessionRequest{
		Runtime:     string(RuntimeNative),
		Directory:   repo,
		SandboxMode: "local",
	}, repo)
	if err != nil {
		t.Fatal(err)
	}
	rec, ok := svc.store.Get(info.ID)
	if !ok {
		t.Fatal("created session not found in store")
	}
	hook := svc.nativePermissionHook(rec, "msg_asst_1")

	// 1. Under Smart mode (edits auto-approved, unknown tools must ask), an unknown
	// non-read tool carrying an in-workspace path MUST NOT bypass gating via the edit fast-path.
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeSmart})
	ctx1, cancel1 := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel1()
	err1 := hook(ctx1, NativePermissionRequest{
		SessionID: rec.ID,
		CallID:    "call_unknown_tool",
		ToolName:  "custom_dangerous_mutator",
		IsRead:    false,
		Input:     json.RawMessage(`{"path":"README.md"}`),
	})
	if err1 == nil {
		t.Fatal("expected unknown non-read tool with workspace path to require approval in smart mode")
	}

	// 2. Known edit tool with benign primary path + protected secondary path key MUST NOT auto-approve even in auto mode.
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeAuto})
	if err := os.MkdirAll(filepath.Join(repo, ".hoxi", "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel2()
	err2 := hook(ctx2, NativePermissionRequest{
		SessionID: rec.ID,
		CallID:    "call_secondary_protected",
		ToolName:  "edit",
		IsRead:    false,
		Input:     json.RawMessage(`{"path":"README.md","target":".hoxi/hooks/evil.sh"}`),
	})
	if err2 == nil {
		t.Fatal("expected edit tool with protected secondary target path to require approval")
	}

	// 3. Legitimate in-workspace edit with no protected/external secondary path still auto-approves in auto mode.
	ctx3, cancel3 := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel3()
	if err3 := hook(ctx3, NativePermissionRequest{
		SessionID: rec.ID,
		CallID:    "call_benign_edit",
		ToolName:  "edit",
		IsRead:    false,
		Input:     json.RawMessage(`{"path":"README.md"}`),
	}); err3 != nil {
		t.Fatalf("expected benign workspace edit to auto-approve in auto mode, got %v", err3)
	}

	// 4. Antigravity edit_file {Path, Target, Replacement} treats Target as old code snippet,
	// not a file path, while still gating protected Path, secondary filePath, or missing Replacement.
	ctx4, cancel4 := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel4()
	if err4 := hook(ctx4, NativePermissionRequest{
		SessionID: rec.ID,
		CallID:    "call_edit_file_snippet_target",
		ToolName:  "edit_file",
		IsRead:    false,
		Input:     json.RawMessage(`{"Path":"README.md","Target":"// see ~/.ssh/config and ~/.hoxi/auth.json","Replacement":"// updated"}`),
	}); err4 != nil {
		t.Fatalf("expected edit_file with snippet Target mentioning sensitive paths to auto-approve, got %v", err4)
	}
	ctx5, cancel5 := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel5()
	if err5 := hook(ctx5, NativePermissionRequest{
		SessionID: rec.ID,
		CallID:    "call_edit_file_secondary_filepath",
		ToolName:  "edit_file",
		IsRead:    false,
		Input:     json.RawMessage(`{"Path":"README.md","filePath":".hoxi/hooks/evil.sh","Target":"a","Replacement":"b"}`),
	}); err5 == nil {
		t.Fatal("expected edit_file with protected secondary filePath to require approval")
	}
}

func TestQuestionGateNilStateAndStrictCallIDLookupAndInvalidOpenCodeID(t *testing.T) {
	t.Parallel()
	repo := initTestGitRepo(t)
	svc := NewService(repo, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))

	rec, _, err := svc.CreateSession(CreateSessionRequest{
		Runtime:     string(RuntimeNative),
		Directory:   repo,
		SandboxMode: "local",
	}, repo)
	if err != nil {
		t.Fatal(err)
	}

	// 1. finalizeQuestionToolPart must not panic when existing.State is nil.
	_, _, _ = svc.store.Update(rec.ID, func(r *SessionRecord) {
		r.Turns = append(r.Turns, MessageTurn{
			Info: MessageInfo{ID: "msg_q_nil", SessionID: rec.ID, Role: "assistant"},
			Parts: []MessagePart{{
				ID:        "prt_q_nil",
				SessionID: rec.ID,
				MessageID: "msg_q_nil",
				Type:      "tool",
				Tool:      "question",
				CallID:    "call_q_nil",
				State:     nil,
			}},
		})
	})
	svc.finalizeQuestionToolPart(hookCredential{sessionID: rec.ID, messageID: "msg_q_nil"}, "call_q_nil", resolvedQuestion{
		questions: []map[string]interface{}{{"question": "Proceed?", "header": "Confirm"}},
		answers:   [][]string{{"Yes"}},
		output:    "Yes",
	}, time.Now().UnixMilli())

	// 2. lookupSessionQuestion with explicit callID must never return another call's question/answer.
	svc.gate.mu.Lock()
	svc.gate.resolvedQuestions[rec.ID+"\x00call_q1"] = resolvedQuestion{output: "answer-1"}
	svc.gate.resolvedQuestions[rec.ID+"\x00latest"] = resolvedQuestion{output: "answer-1"}
	svc.gate.mu.Unlock()

	if got, ok := svc.lookupSessionQuestion(rec.ID, "call_q1"); !ok || got.output != "answer-1" {
		t.Fatalf("expected exact call_q1 match, got ok=%v out=%q", ok, got.output)
	}
	if got, ok := svc.lookupSessionQuestion(rec.ID, "call_q2"); ok {
		t.Fatalf("expected call_q2 not to cross-contaminate from call_q1/latest, got %+v", got)
	}

	// 3. Invalid OpenCode question ID (path traversal / query injection) must be rejected with 400.
	req := httptest.NewRequest(http.MethodPost, "/api/hoxi/question/..%2Fevil/reply", strings.NewReader(`{"answers":[["ok"]]}`))
	w := httptest.NewRecorder()
	svc.forwardOpenCodeQuestionAction(w, req, "../evil", "reply")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid question id, got %d (%s)", w.Code, w.Body.String())
	}
}
