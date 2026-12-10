package runner

import (
	"testing"
)

func TestProjectCanonicalNativeHistoryReplaysModelOutputNotice(t *testing.T) {
	svc := NewService(t.TempDir(), nil, nil, "")
	turns := []MessageTurn{
		{
			Info: MessageInfo{ID: "msg_u_1", Role: "user"},
			Parts: []MessagePart{
				{ID: "prt_u_1", Type: "text", Text: "Inspect cfg.go"},
			},
		},
		{
			Info: MessageInfo{ID: "msg_a_1", Role: "assistant", ProviderID: "openai", ModelID: "gpt-5.4"},
			Parts: []MessagePart{
				{
					ID:     "prt_tool_1",
					Type:   "tool",
					Tool:   "read",
					CallID: "call_r3",
					Metadata: map[string]interface{}{
						"step": 1,
					},
					State: &ToolState{
						Status: "completed",
						Input:  map[string]interface{}{"filePath": "cfg.go"},
						Output: "1: package cfg\n",
						Metadata: map[string]interface{}{
							"step":              1,
							"outcome":           ToolOutcomeCompleted,
							"modelOutputNotice": "[loop guard notice: identical read call executed 3 times without intervening workspace changes; avoid repeating this exact call]",
						},
					},
				},
				{
					ID:     "prt_tool_2",
					Type:   "tool",
					Tool:   "bash",
					CallID: "call_b6",
					Metadata: map[string]interface{}{
						"step": 2,
					},
					State: &ToolState{
						Status: "error",
						Input:  map[string]interface{}{"command": "go test ./..."},
						Error:  "exit status 1",
						Metadata: map[string]interface{}{
							"step":              2,
							"outcome":           ToolOutcomeFailed,
							"modelOutputNotice": "[step budget notice: 6/8 steps used (2 remaining). Stop broad exploration now; complete edits, run targeted verification, and prepare your concise final summary.]",
						},
					},
				},
			},
		},
	}

	msgs := svc.projectCanonicalNativeHistory(t.TempDir(), turns, "openai", "gpt-5.4")
	got := map[string]string{}
	for _, m := range msgs {
		for _, b := range m.Content {
			if b.Type == "tool_result" {
				got[b.ToolUseID] = b.Text
			}
		}
	}

	wantRead := "1: package cfg\n\n[loop guard notice: identical read call executed 3 times without intervening workspace changes; avoid repeating this exact call]"
	if got["call_r3"] != wantRead {
		t.Fatalf("replayed completed tool_result mismatch:\ngot:  %q\nwant: %q", got["call_r3"], wantRead)
	}
	wantBash := "exit status 1\n\n[step budget notice: 6/8 steps used (2 remaining). Stop broad exploration now; complete edits, run targeted verification, and prepare your concise final summary.]"
	if got["call_b6"] != wantBash {
		t.Fatalf("replayed error tool_result mismatch:\ngot:  %q\nwant: %q", got["call_b6"], wantBash)
	}
}
