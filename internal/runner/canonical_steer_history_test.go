package runner

import (
	"path/filepath"
	"testing"
)

func TestCanonicalHistoryReplaysSteerCancelledToolsWithoutMergingSteerIntoToolResult(t *testing.T) {
	root := t.TempDir()
	svc := NewService(root, nil, nil, filepath.Join(root, "sessions.json"))

	turns := []MessageTurn{
		{
			Info:  MessageInfo{ID: "msg_u1", Role: "user"},
			Parts: []MessagePart{{ID: "p_u1", Type: "text", Text: "Apply patch"}},
		},
		{
			Info: MessageInfo{
				ID:         "msg_a1",
				Role:       "assistant",
				ProviderID: "ainode-pro",
				ModelID:    "gpt-6.2-sol",
				Finish:     "tool-calls",
			},
			Parts: []MessagePart{
				{
					ID:     "p_steer_skip",
					Type:   "tool",
					Tool:   "apply_patch",
					CallID: "call_steer_skip",
					State: &ToolState{
						Status: "error",
						Input:  map[string]interface{}{"patch": "*** Begin Patch\n*** End Patch"},
						Error:  "[Skipped: new user steering input received]",
						Metadata: map[string]interface{}{
							"outcome":        ToolOutcomeCancelled,
							"skippedBySteer": true,
							"step":           1,
						},
					},
				},
				{
					ID:     "p_steer_cancel",
					Type:   "tool",
					Tool:   "webfetch",
					CallID: "call_steer_cancel",
					State: &ToolState{
						Status: "error",
						Input:  map[string]interface{}{"url": "https://example.com"},
						Error:  "[Cancelled: new user steering input received]",
						Metadata: map[string]interface{}{
							"outcome":        ToolOutcomeCancelled,
							"skippedBySteer": false,
							"step":           1,
						},
					},
				},
				{
					ID:     "p_abort_cancel",
					Type:   "tool",
					Tool:   "read",
					CallID: "call_abort_cancel",
					State: &ToolState{
						Status: "error",
						Input:  map[string]interface{}{"filePath": "a.go"},
						Error:  "Read-only tool execution was cancelled.",
						Metadata: map[string]interface{}{
							"outcome": ToolOutcomeCancelled,
							"step":    1,
						},
					},
				},
			},
		},
		{
			Info:  MessageInfo{ID: "msg_u2", Role: "user", SteerDelivery: steerConsumed},
			Parts: []MessagePart{{ID: "p_u2", Type: "text", Text: "Stop and check direction first"}},
		},
		{
			Info: MessageInfo{
				ID:         "msg_a2",
				Role:       "assistant",
				ProviderID: "ainode-pro",
				ModelID:    "gpt-6.2-sol",
				Finish:     "stop",
			},
			Parts: []MessagePart{{ID: "p_a2", Type: "text", Text: "Paused."}},
		},
	}

	got := svc.projectCanonicalNativeHistory(root, turns, "ainode-pro", "gpt-6.2-sol")
	// Expected exact 5-message live layout:
	// [0] user("Apply patch")
	// [1] assistant(tool_use(call_steer_skip), tool_use(call_steer_cancel))  -- non-steer cancelled read is still dropped
	// [2] user(tool_result(call_steer_skip), tool_result(call_steer_cancel))
	// [3] user("Stop and check direction first")                             -- NOT merged into [2] tool_result
	// [4] assistant("Paused.")
	if len(got) != 5 {
		t.Fatalf("expected 5 projected messages matching live steer layout, got %d: %+v", len(got), got)
	}
	if len(got[1].Content) != 2 || got[1].Content[0].ID != "call_steer_skip" || got[1].Content[1].ID != "call_steer_cancel" {
		t.Fatalf("expected steer-aborted tool_use blocks replayed and non-steer cancelled read dropped, got: %+v", got[1].Content)
	}
	if len(got[2].Content) != 2 || got[2].Content[0].ToolUseID != "call_steer_skip" || !got[2].Content[0].IsError ||
		got[2].Content[0].Text != "[Skipped: new user steering input received]" ||
		got[2].Content[1].ToolUseID != "call_steer_cancel" || got[2].Content[1].Text != "[Cancelled: new user steering input received]" {
		t.Fatalf("unexpected steer-aborted tool_result blocks: %+v", got[2].Content)
	}
	if got[3].Role != "user" || len(got[3].Content) != 1 || got[3].Content[0].Text != "Stop and check direction first" {
		t.Fatalf("expected consumed steer user turn to stay separate from tool_result, got: %+v", got[3])
	}
	if got[4].Role != "assistant" || len(got[4].Content) != 1 || got[4].Content[0].Text != "Paused." {
		t.Fatalf("unexpected final assistant message: %+v", got[4])
	}

	// mergeTrailingUserHistory must likewise keep a new plain prompt separate from a trailing tool_result message.
	histTailTool := got[:3]
	remHist, remUser := mergeTrailingUserHistory(histTailTool, []NativeContentBlock{{Type: "text", Text: "next"}})
	if len(remHist) != 3 || len(remUser) != 1 || remUser[0].Text != "next" {
		t.Fatalf("mergeTrailingUserHistory merged plain prompt into tool_result: hist=%+v user=%+v", remHist, remUser)
	}
}
