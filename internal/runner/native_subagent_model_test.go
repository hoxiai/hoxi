package runner

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestNativeSubagentBridgePropagatesHeterogeneousChildModelAndRole(t *testing.T) {
	t.Parallel()
	svc := NewService(t.TempDir(), nil, nil, filepath.Join(t.TempDir(), "sessions"))
	parent := SessionRecord{
		ID:           "ses_native_parent",
		Runtime:      string(RuntimeNative),
		ProviderID:   "anthropic",
		ModelID:      "claude-opus-4-6",
		Mode:         "build",
		ProjectDir:   "/repo",
		WorktreePath: "/repo",
		Title:        "Parent Opus Turn",
	}
	if err := svc.store.Put(parent); err != nil {
		t.Fatal(err)
	}
	userMsg := MessageInfo{ID: "msg_u_1", SessionID: parent.ID, Role: "user"}
	svc.store.UpsertTurnInfo(parent.ID, userMsg)

	tr := NewTurnTranslator(parent.ID, string(RuntimeNative), "msg_a_1", userMsg.ID, parent.ProviderID, parent.ModelID, "build", "")
	tr.CreateChild = svc.childSessionFactory(parent, parent.ModelID, "plan")
	bridge := newNativeSubagentBridge(svc, parent.ID, parent.ModelID, tr)
	svc.broadcastRouted(parent.ID, tr.InitialEvents(userMsg, nil))

	nowMs := int64(1700000000000)
	taskPart := MessagePart{
		ID:        "tool_1",
		SessionID: parent.ID,
		MessageID: "msg_a_1",
		Type:      "tool",
		Tool:      "task",
		CallID:    "call_sub_1",
		State: &ToolState{
			Status: "running",
			Title:  "Locate auth middleware",
		},
	}
	bridge.enrichParentTaskPart(&taskPart, nowMs)
	svc.broadcastRouted(parent.ID, []SSEEvent{partUpdated(taskPart)})

	startEvts := bridge.handleChildEvent(NativeEvent{
		Kind:         NativeEventSubtaskStart,
		ParentCallID: "call_sub_1",
		Title:        "[explore] Locate auth middleware",
		Text:         "Find token verification entrypoints",
		Metadata: map[string]any{
			"subagent_type": "explore",
			"providerID":    "google",
			"modelID":       "gemini-2.5-flash",
			"model":         "google/gemini-2.5-flash",
			"routing":       "agent_config",
			"readOnly":      true,
			"mode":          "plan",
		},
	}, nowMs+10)
	svc.broadcastRouted(parent.ID, startEvts)

	endEvts := bridge.handleChildEvent(NativeEvent{
		Kind:         NativeEventSubtaskEnd,
		ParentCallID: "call_sub_1",
	}, nowMs+50)
	svc.broadcastRouted(parent.ID, endEvts)

	ids := tr.ChildSessionIDs()
	if len(ids) != 1 {
		t.Fatalf("expected 1 child session, got %v", ids)
	}
	childRec, ok := svc.store.Get(ids[0])
	if !ok {
		t.Fatalf("child session %s not found in store", ids[0])
	}
	if childRec.ProviderID != "google" || childRec.ModelID != "gemini-2.5-flash" || childRec.Mode != "plan" {
		t.Fatalf("expected child session google/gemini-2.5-flash (mode=plan), got provider=%q model=%q mode=%q",
			childRec.ProviderID, childRec.ModelID, childRec.Mode)
	}
	if len(childRec.Turns) < 2 || childRec.Turns[1].Info.ProviderID != "google" || childRec.Turns[1].Info.ModelID != "gemini-2.5-flash" || childRec.Turns[1].Info.Agent != "explore" {
		t.Fatalf("expected child assistant turn metadata google/gemini-2.5-flash agent=explore, got %+v", childRec.Turns)
	}

	bridge.mu.Lock()
	storedParentPart := bridge.taskParts["call_sub_1"]
	bridge.mu.Unlock()
	if storedParentPart.State == nil ||
		storedParentPart.State.Metadata["providerID"] != "google" ||
		storedParentPart.State.Metadata["modelID"] != "gemini-2.5-flash" ||
		storedParentPart.State.Metadata["model"] != "google/gemini-2.5-flash" ||
		storedParentPart.State.Metadata["subagent_type"] != "explore" ||
		storedParentPart.State.Metadata["sessionId"] != ids[0] {
		t.Fatalf("expected parent task part metadata to carry child model & sessionId, got %+v", storedParentPart.State)
	}
}

func TestNativeSubagentBridgeThrottlesBurstHeartbeatsButPropagatesStateChanges(t *testing.T) {
	t.Parallel()
	svc := NewService(t.TempDir(), nil, nil, filepath.Join(t.TempDir(), "sessions"))
	parent := SessionRecord{
		ID:           "ses_native_throttle",
		Runtime:      string(RuntimeNative),
		ProviderID:   "openai",
		ModelID:      "gpt-5",
		Mode:         "build",
		ProjectDir:   "/repo",
		WorktreePath: "/repo",
		Title:        "Parent Throttle Turn",
	}
	if err := svc.store.Put(parent); err != nil {
		t.Fatal(err)
	}
	userMsg := MessageInfo{ID: "msg_u_1", SessionID: parent.ID, Role: "user"}
	svc.store.UpsertTurnInfo(parent.ID, userMsg)

	tr := NewTurnTranslator(parent.ID, string(RuntimeNative), "msg_a_1", userMsg.ID, parent.ProviderID, parent.ModelID, "build", "")
	tr.CreateChild = svc.childSessionFactory(parent, parent.ModelID, "build")
	bridge := newNativeSubagentBridge(svc, parent.ID, parent.ModelID, tr)

	nowMs := int64(1700000000000)
	taskPart := MessagePart{
		ID:        "tool_1",
		SessionID: parent.ID,
		MessageID: "msg_a_1",
		Type:      "tool",
		Tool:      "task",
		CallID:    "call_sub_throttle",
		State:     &ToolState{Status: "running", Title: "Build feature"},
	}
	bridge.enrichParentTaskPart(&taskPart, nowMs)

	countParentPartUpdates := func(evts []SSEEvent) int {
		n := 0
		for _, e := range evts {
			if e.Type != "message.part.updated" {
				continue
			}
			if p, ok := e.Properties["part"].(MessagePart); ok && p.SessionID == parent.ID && p.ID == "tool_1" {
				n++
			}
		}
		return n
	}

	// SubtaskStart must immediately emit parent part update with sessionId.
	startEvts := bridge.handleChildEvent(NativeEvent{
		Kind:         NativeEventSubtaskStart,
		ParentCallID: "call_sub_throttle",
		Title:        "Build feature",
		Metadata:     map[string]any{"subagent_type": "general", "mode": "build"},
	}, nowMs+10)
	if got := countParentPartUpdates(startEvts); got != 1 {
		t.Fatalf("expected 1 parent update on SubtaskStart, got %d", got)
	}

	// Burst of 5 read-only child tool events inside 200ms should not duplicate parent task snapshots.
	burstParentUpdates := 0
	for i, dt := range []int64{40, 70, 100, 130, 160} {
		evts := bridge.handleChildEvent(NativeEvent{
			Kind:         NativeEventToolRunning,
			ParentCallID: "call_sub_throttle",
			CallID:       "r_" + string(rune('a'+i)),
			ToolName:     "read",
		}, nowMs+dt)
		burstParentUpdates += countParentPartUpdates(evts)
	}
	if burstParentUpdates != 0 {
		t.Fatalf("expected burst read heartbeats within 5s to be throttled, got %d parent updates", burstParentUpdates)
	}

	// First mutating child tool must flip mutated=true and emit immediately even within 5s.
	mutEvts := bridge.handleChildEvent(NativeEvent{
		Kind:         NativeEventToolRunning,
		ParentCallID: "call_sub_throttle",
		CallID:       "w_1",
		ToolName:     "write",
	}, nowMs+200)
	if got := countParentPartUpdates(mutEvts); got != 1 {
		t.Fatalf("expected immediate parent update when child first mutates workspace, got %d", got)
	}

	// Subsequent tool event 100ms later stays throttled.
	soonEvts := bridge.handleChildEvent(NativeEvent{
		Kind:         NativeEventToolCompleted,
		ParentCallID: "call_sub_throttle",
		CallID:       "w_1",
		ToolName:     "write",
	}, nowMs+300)
	if got := countParentPartUpdates(soonEvts); got != 0 {
		t.Fatalf("expected rapid post-mutation event within 5s to stay throttled, got %d", got)
	}

	// Activity >= 5s after last emit refreshes lastActivityAt on parent task part.
	laterEvts := bridge.handleChildEvent(NativeEvent{
		Kind:         NativeEventToolRunning,
		ParentCallID: "call_sub_throttle",
		CallID:       "r_late",
		ToolName:     "read",
	}, nowMs+5500)
	if got := countParentPartUpdates(laterEvts); got != 1 {
		t.Fatalf("expected heartbeat parent update once >=5s elapsed, got %d", got)
	}

	// SubtaskEnd always emits immediately.
	endEvts := bridge.handleChildEvent(NativeEvent{
		Kind:         NativeEventSubtaskEnd,
		ParentCallID: "call_sub_throttle",
		Metadata:     map[string]any{"mutated": true},
	}, nowMs+5600)
	if got := countParentPartUpdates(endEvts); got != 1 {
		t.Fatalf("expected immediate parent update on SubtaskEnd, got %d", got)
	}
}

func TestNativeSubagentBridgeTracksToolCallAndAttributesApprovalsAndDoomLoop(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	svc := NewService(dir, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeSmart})
	parent := SessionRecord{
		ID:           "ses_native_sub_attr",
		Runtime:      string(RuntimeNative),
		ProviderID:   "openai",
		ModelID:      "gpt-5",
		Mode:         "build",
		ProjectDir:   dir,
		WorktreePath: dir,
		Title:        "Parent Native Turn",
	}
	if err := svc.store.Put(parent); err != nil {
		t.Fatal(err)
	}
	tr := NewTurnTranslator(parent.ID, string(RuntimeNative), "msg_a_1", "msg_u_1", parent.ProviderID, parent.ModelID, "build", "")
	tr.CreateChild = svc.childSessionFactory(parent, parent.ModelID, "build")
	bridge := newNativeSubagentBridge(svc, parent.ID, parent.ModelID, tr)

	nowMs := int64(1700000000000)
	bridge.handleChildEvent(NativeEvent{Kind: NativeEventSubtaskStart, ParentCallID: "call_task_1", Title: "Worker 1"}, nowMs)
	bridge.handleChildEvent(NativeEvent{Kind: NativeEventSubtaskStart, ParentCallID: "call_task_2", Title: "Worker 2"}, nowMs+1)
	child1 := tr.ChildSessionIDForKey("call_task_1")
	child2 := tr.ChildSessionIDForKey("call_task_2")
	if child1 == "" || child2 == "" || child1 == child2 {
		t.Fatalf("expected two distinct child sessions, got %q and %q", child1, child2)
	}

	// NativeEventToolRunning arrives before PermissionHook, registering CallID -> childID.
	bridge.handleChildEvent(NativeEvent{
		Kind:         NativeEventToolRunning,
		ParentCallID: "call_task_1",
		CallID:       "call_child1_bash",
		ToolName:     "bash",
	}, nowMs+10)
	if got := bridge.childSessionForToolCall("call_child1_bash"); got != child1 {
		t.Fatalf("childSessionForToolCall = %q, want %q", got, child1)
	}

	// Two parallel subagents running identical reads must not cross-trigger doom_loop.
	hook := svc.nativePermissionHook(parent, "msg_a_1")
	readIn, err := json.Marshal(map[string]string{"filePath": filepath.Join(dir, "a.txt")})
	if err != nil {
		t.Fatal(err)
	}
	for i, tc := range []struct{ sub, cid string }{
		{child1, "r1"}, {child1, "r2"}, {child2, "r3"}, {child2, "r4"},
	} {
		if err := hook(context.Background(), NativePermissionRequest{
			SessionID: parent.ID, SubagentSessionID: tc.sub, CallID: tc.cid, ToolName: "read", Input: readIn, IsRead: true,
		}); err != nil {
			t.Fatalf("parallel read %d (%s) unexpectedly failed: %v", i, tc.sub, err)
		}
	}

	// Child bash call needing approval carries subagentSessionID on SSE + audit.
	events, unsub := svc.Subscribe(parent.ID)
	defer unsub()
	errCh := make(chan error, 1)
	go func() {
		errCh <- hook(context.Background(), NativePermissionRequest{
			SessionID:         parent.ID,
			SubagentSessionID: bridge.childSessionForToolCall("call_child1_bash"),
			CallID:            "call_child1_bash",
			ToolName:          "bash",
			Input:             json.RawMessage(`{"command":"rm -rf tmp"}`),
		})
	}()

	asked := waitForEvent(t, events, "permission.asked")
	if asked.Properties["sessionID"] != parent.ID {
		t.Fatalf("expected root sessionID %q, got %v", parent.ID, asked.Properties["sessionID"])
	}
	if asked.Properties["subagentSessionID"] != child1 {
		t.Fatalf("expected subagentSessionID %q, got %v", child1, asked.Properties["subagentSessionID"])
	}
	meta, _ := asked.Properties["metadata"].(map[string]interface{})
	if meta["subagentSessionID"] != child1 {
		t.Fatalf("expected metadata.subagentSessionID %q, got %v", child1, meta["subagentSessionID"])
	}
	reqID, _ := asked.Properties["id"].(string)
	replyReq := httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/permission/"+reqID+"/reply", strings.NewReader(`{"reply":"once"}`))
	replyRec := httptest.NewRecorder()
	svc.replyRunnerPermission(replyRec, replyReq, reqID)
	if replyRec.Code != http.StatusOK {
		t.Fatalf("replyRunnerPermission status=%d body=%s", replyRec.Code, replyRec.Body.String())
	}
	if err := <-errCh; err != nil {
		t.Fatalf("expected nativePermissionHook to succeed after approval, got %v", err)
	}

	childAudit := svc.audit.list(child1, 10)
	if len(childAudit) != 1 || childAudit[0].SessionID != parent.ID || childAudit[0].SubagentSessionID != child1 {
		t.Fatalf("expected native subagent audit entry queryable by child ID, got %+v", childAudit)
	}

	// Native subagent question carries subagentSessionID on both top-level and metadata.
	bridge.handleChildEvent(NativeEvent{
		Kind:         NativeEventToolRunning,
		ParentCallID: "call_task_1",
		CallID:       "call_child1_question",
		ToolName:     "question",
	}, nowMs+15)
	asker := svc.nativeQuestionAsker(parent, "msg_a_1", bridge.childSessionForToolCall)
	qErrCh := make(chan error, 1)
	go func() {
		_, _, err := asker(context.Background(), "call_child1_question", `{"questions":[{"question":"Proceed?","options":[{"label":"Yes"}]}]}`)
		qErrCh <- err
	}()
	qAsked := waitForEvent(t, events, "question.asked")
	if qAsked.Properties["sessionID"] != parent.ID || qAsked.Properties["subagentSessionID"] != child1 {
		t.Fatalf("expected native subagent question top-level attribution %q, got %+v", child1, qAsked.Properties)
	}
	qMeta, _ := qAsked.Properties["metadata"].(map[string]interface{})
	if qMeta["subagentSessionID"] != child1 {
		t.Fatalf("expected native subagent question metadata.subagentSessionID %q, got %+v", child1, qMeta)
	}
	qID, _ := qAsked.Properties["id"].(string)
	qReply := httptest.NewRequest(http.MethodPost, "/api/hoxi/question/"+qID+"/reply", strings.NewReader(`{"answers":[["Yes"]]}`))
	qRec := httptest.NewRecorder()
	svc.replyRunnerQuestion(qRec, qReply, qID)
	if qRec.Code != http.StatusOK {
		t.Fatalf("replyRunnerQuestion status=%d body=%s", qRec.Code, qRec.Body.String())
	}
	if err := <-qErrCh; err != nil {
		t.Fatalf("expected nativeQuestionAsker to succeed after reply, got %v", err)
	}

	// Completing the tool / ending subtask clears activeCallChild cleanly.
	bridge.handleChildEvent(NativeEvent{Kind: NativeEventToolCompleted, ParentCallID: "call_task_1", CallID: "call_child1_question", ToolName: "question"}, nowMs+18)
	bridge.handleChildEvent(NativeEvent{Kind: NativeEventToolCompleted, ParentCallID: "call_task_1", CallID: "call_child1_bash", ToolName: "bash"}, nowMs+20)
	bridge.handleChildEvent(NativeEvent{Kind: NativeEventSubtaskEnd, ParentCallID: "call_task_1"}, nowMs+30)
	bridge.mu.Lock()
	leaked := len(bridge.activeCallChild)
	bridge.mu.Unlock()
	if leaked != 0 {
		t.Fatalf("expected activeCallChild to be empty after subtask end, leaked=%d", leaked)
	}
}

func TestNativeSubagentBridgePersistsChildFailureError(t *testing.T) {
	t.Parallel()
	svc := NewService(t.TempDir(), nil, nil, filepath.Join(t.TempDir(), "sessions"))
	parent := SessionRecord{
		ID:           "ses_native_err_parent",
		Runtime:      string(RuntimeNative),
		ProviderID:   "openai",
		ModelID:      "gpt-5",
		Mode:         "build",
		ProjectDir:   "/repo",
		WorktreePath: "/repo",
		Title:        "Parent Turn",
	}
	if err := svc.store.Put(parent); err != nil {
		t.Fatal(err)
	}
	userMsg := MessageInfo{ID: "msg_u_err", SessionID: parent.ID, Role: "user"}
	svc.store.UpsertTurnInfo(parent.ID, userMsg)

	tr := NewTurnTranslator(parent.ID, string(RuntimeNative), "msg_a_err", userMsg.ID, parent.ProviderID, parent.ModelID, "build", "")
	tr.CreateChild = svc.childSessionFactory(parent, parent.ModelID, "build")
	bridge := newNativeSubagentBridge(svc, parent.ID, parent.ModelID, tr)
	svc.broadcastRouted(parent.ID, tr.InitialEvents(userMsg, nil))

	nowMs := int64(1700000000000)
	startEvts := bridge.handleChildEvent(NativeEvent{
		Kind:         NativeEventSubtaskStart,
		ParentCallID: "call_sub_fail",
		Title:        "Implement storage region",
		Text:         "Edit files and verify",
		Metadata: map[string]any{
			"subagent_type": "general",
			"providerID":    "openai",
			"modelID":       "gpt-5",
			"mode":          "build",
		},
	}, nowMs)
	svc.broadcastRouted(parent.ID, startEvts)

	endEvts := bridge.handleChildEvent(NativeEvent{
		Kind:         NativeEventSubtaskEnd,
		ParentCallID: "call_sub_fail",
		ErrorText:    "HTTP 403: subscription quota exceeded",
		Metadata: map[string]any{
			"subagent_type": "general",
			"statusCode":    http.StatusForbidden,
			"mutated":       true,
		},
	}, nowMs+100)
	svc.broadcastRouted(parent.ID, endEvts)

	ids := tr.ChildSessionIDs()
	if len(ids) != 1 {
		t.Fatalf("expected 1 child session, got %v", ids)
	}
	childRec, ok := svc.store.Get(ids[0])
	if !ok || len(childRec.Turns) < 2 {
		t.Fatalf("expected persisted child assistant turn, ok=%v turns=%d", ok, len(childRec.Turns))
	}
	asst := childRec.Turns[1].Info
	if asst.Finish != "aborted" {
		t.Fatalf("expected child finish=aborted, got %q", asst.Finish)
	}
	if asst.Error == nil || asst.Error.Data == nil {
		t.Fatalf("expected child MessageInfo.Error to be populated, got %+v", asst)
	}
	if asst.Error.Data.StatusCode != http.StatusForbidden ||
		!strings.Contains(asst.Error.Data.Message, "subscription quota exceeded") ||
		asst.Error.Data.Kind != "quota" {
		t.Fatalf("expected classified quota/403 child error, got %+v", asst.Error.Data)
	}
}
