package runner

import (
	"path/filepath"
	"testing"
)

func TestCanonicalHistoryPersistsAndScopesResponsesPhase(t *testing.T) {
	meta := buildNativeTextMeta(NativeEvent{Step: 2, Metadata: map[string]any{"phase": "commentary"}})
	if meta["step"] != 2 || meta["phase"] != "commentary" {
		t.Fatalf("expected step and phase in text meta, got %+v", meta)
	}
	svc := NewService(t.TempDir(), nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	defer svc.CloseAll()
	turns := []MessageTurn{
		{Info: MessageInfo{ID: "msg_u1", Role: "user"}, Parts: []MessagePart{{Type: "text", Text: "Fix bug"}}},
		{
			Info: MessageInfo{ID: "msg_a1", Role: "assistant", ProviderID: "openai", ModelID: "gpt-6-astra"},
			Parts: []MessagePart{
				{Type: "text", Text: "Checking file", Metadata: map[string]any{"step": 1, "phase": "commentary"}},
				{Type: "text", Text: "Fixed bug", Metadata: map[string]any{"step": 1, "phase": "final_answer"}},
			},
		},
	}
	same := svc.projectCanonicalNativeHistory(svc.rootDir, turns, "openai", "gpt-6-astra")
	if len(same) != 2 || len(same[1].Content) != 2 || same[1].Content[0].Phase != "commentary" || same[1].Content[1].Phase != "final_answer" {
		t.Fatalf("expected same-model replay to preserve phase metadata, got %+v", same)
	}
	switched := svc.projectCanonicalNativeHistory(svc.rootDir, turns, "anthropic", "claude-sonnet-4-6")
	if len(switched) != 2 || switched[1].Content[0].Phase != "" || switched[1].Content[1].Phase != "" {
		t.Fatalf("expected cross-model replay to clear OpenAI phase metadata, got %+v", switched)
	}

	// Verify blockOrder restores interleaved [thinking(1), text(2), tool_use(3), text(4)]
	// even when live persistence wrote text(4) before tool(3) finished.
	txtMeta := buildNativeTextMeta(NativeEvent{Step: 1, Metadata: map[string]any{"phase": "commentary", "blockOrder": 2}})
	if txtMeta["blockOrder"] != 2 {
		t.Fatalf("expected blockOrder in text meta, got %+v", txtMeta)
	}
	thinkMeta := buildNativeReasoningMeta("openai", "gpt-6-astra", NativeEvent{Step: 1, Signature: "enc_1", Metadata: map[string]any{"blockOrder": 1}})
	if thinkMeta["blockOrder"] != 1 {
		t.Fatalf("expected blockOrder in reasoning meta, got %+v", thinkMeta)
	}
	interleaved := []MessageTurn{
		{Info: MessageInfo{ID: "msg_u1", Role: "user"}, Parts: []MessagePart{{Type: "text", Text: "Read files"}}},
		{
			Info: MessageInfo{ID: "msg_a1", Role: "assistant", ProviderID: "openai", ModelID: "gpt-6-astra"},
			Parts: []MessagePart{
				{Type: "reasoning", Text: "plan", Metadata: map[string]any{"step": 1, "providerID": "openai", "modelID": "gpt-6-astra", "signature": "enc_1", "blockOrder": 1}},
				{Type: "text", Text: "Checking a.txt", Metadata: map[string]any{"step": 1, "phase": "commentary", "blockOrder": 2}},
				{Type: "text", Text: "Done checking", Metadata: map[string]any{"step": 1, "phase": "commentary", "blockOrder": 4}},
				{Type: "tool", Tool: "read", CallID: "c1", Metadata: map[string]any{"step": 1}, State: &ToolState{
					Status: "completed", Input: map[string]any{"filePath": "a.txt"}, Output: "ok",
					Metadata: map[string]any{"step": 1, "blockOrder": 3},
				}},
			},
		},
	}
	replayed := svc.projectCanonicalNativeHistory(svc.rootDir, interleaved, "openai", "gpt-6-astra")
	if len(replayed) != 3 || len(replayed[1].Content) != 4 {
		t.Fatalf("expected 3 messages with 4 assistant blocks, got %+v", replayed)
	}
	gotTypes := []string{
		replayed[1].Content[0].Type,
		replayed[1].Content[1].Type,
		replayed[1].Content[2].Type,
		replayed[1].Content[3].Type,
	}
	wantTypes := []string{"thinking", "text", "tool_use", "text"}
	for i := range wantTypes {
		if gotTypes[i] != wantTypes[i] {
			t.Fatalf("interleaved replay order mismatch: got %v, want %v", gotTypes, wantTypes)
		}
	}
}

func TestCollectKeptHistoryToolMediaEntriesHonorsBlockOrder(t *testing.T) {
	// 5 browser screenshots persisted in reverse of blockOrder (completion order != live blockOrder).
	// Trigger=4, keep=2 must retain blockOrder 4 and 5 (origIdx 1 and 0), matching live order.
	parts := make([]MessagePart, 5)
	for i := 0; i < 5; i++ {
		parts[i] = MessagePart{
			Type:     "tool",
			Tool:     "hoxi_browser",
			CallID:   "b_" + string(rune('a'+i)),
			Metadata: map[string]any{"step": 1},
			State: &ToolState{
				Status: "completed",
				Metadata: map[string]any{
					"step":       1,
					"blockOrder": 5 - i,
					"mediaAttachments": []map[string]any{
						{"id": "att_" + string(rune('a'+i)), "mime": "image/png", "filename": "shot.png"},
					},
				},
			},
		}
	}
	turns := []MessageTurn{{
		Info:  MessageInfo{ID: "msg_a1", Role: "assistant"},
		Parts: parts,
	}}
	kept := collectKeptHistoryToolMediaEntries(turns, 0, 0, replayToolMediaTrigger, replayToolMediaKeep, isEphemeralScreenshotHistoryTool)
	if len(kept) != 2 || !kept[[3]int{0, 0, 0}] || !kept[[3]int{0, 1, 0}] {
		t.Fatalf("expected blockOrder 5 & 4 (origIdx 0 & 1) to be kept, got %+v", kept)
	}
}
