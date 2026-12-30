package turnstream

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizeRunnerToolMCPFallbackTitles(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		rawName  string
		params   map[string]interface{}
		wantTool string
		wantTit  string
	}{
		{
			name:     "agy call_mcp_tool",
			rawName:  "call_mcp_tool",
			params:   map[string]interface{}{"ServerName": "store-mcp", "ToolName": "store_product_save_draft"},
			wantTool: "call_mcp_tool",
			wantTit:  "store-mcp:store_product_save_draft",
		},
		{
			name:     "claude mcp prefixed tool",
			rawName:  "mcp__github__create_issue",
			params:   map[string]interface{}{"title": "Fix bug"},
			wantTool: "mcp__github__create_issue",
			wantTit:  "github:create_issue",
		},
		{
			name:     "native mcp_call_tool",
			rawName:  "mcp_call_tool",
			params:   map[string]interface{}{"server": "postgres", "tool": "query"},
			wantTool: "mcp_call_tool",
			wantTit:  "postgres:query",
		},
		{
			name:     "native mcp_list_tools with server",
			rawName:  "mcp_list_tools",
			params:   map[string]interface{}{"server": "store-mcp"},
			wantTool: "mcp_list_tools",
			wantTit:  "store-mcp",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			norm, title, _ := normalizeRunnerTool(tc.rawName, tc.params)
			if norm != tc.wantTool || title != tc.wantTit {
				t.Fatalf("normalizeRunnerTool(%q) = (%q, %q), want (%q, %q)", tc.rawName, norm, title, tc.wantTool, tc.wantTit)
			}
		})
	}
}

func TestAgyCallMCPToolTranscriptBackfillAndHydration(t *testing.T) {
	binRoot := t.TempDir()
	t.Setenv("GEMINI_HOME", binRoot)

	convID := "conv-mcp-backfill-1"
	logDir := agyTranscriptLogDir(filepath.Join(binRoot, "antigravity-cli", "brain"), convID)
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rows := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","content":"Upload product photo"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"call_mcp_tool","args":{"ServerName":"\"work-local-store\"","ToolName":"\"store_local_media_upload\"","Arguments":"{\"localPath\":\"/tmp/hero-01.jpg\"}"}}]}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(rows), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Live translator recovers omitted call_mcp_tool parameters from transcript.
	tr := NewTurnTranslator("ses_1", string(RuntimeAntigravity), "msg_live_mcp", "msg_u_1", "antigravity", "gemini-4-argon-high", "build", convID)
	tr.FeedLine(`{"event":"init","conversation_id":"` + convID + `","init":{"model":"gemini-4-argon-high"}}`)
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + convID + `","step_index":2,"state":"ACTIVE","step_type":"tool","tool_name":"call_mcp_tool","tool_info":{"name":"call_mcp_tool","parameters":{}}}}`)
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + convID + `","step_index":2,"state":"ERROR","step_type":"tool","tool_name":"call_mcp_tool","tool_info":{"name":"call_mcp_tool","parameters":{},"error":{"type":"ERROR","message":"-32005 RATE_LIMITED MCP write limit"}}}}`)

	livePart, ok := tr.Part("prt_msg_live_mcp_tool_2")
	if !ok || livePart.State == nil {
		t.Fatalf("missing live call_mcp_tool part")
	}
	if livePart.State.Title != "work-local-store:store_local_media_upload" {
		t.Fatalf("live Title = %q, want work-local-store:store_local_media_upload", livePart.State.Title)
	}
	if livePart.State.Input["ToolName"] != "store_local_media_upload" {
		t.Fatalf("live Input missing ToolName: %+v", livePart.State.Input)
	}
	argsMap, ok := livePart.State.Input["Arguments"].(map[string]interface{})
	if !ok || argsMap["localPath"] != "/tmp/hero-01.jpg" {
		t.Fatalf("live Input missing decoded Arguments: %+v", livePart.State.Input)
	}

	// 2. Persisted history hydration backfills old call_mcp_tool parts with empty input.
	turns := []MessageTurn{
		{
			Info: MessageInfo{ID: "msg_old_1", SessionID: "ses_1", Role: "assistant"},
			Parts: []MessagePart{
				{
					ID:     "prt_msg_old_1_tool_2",
					Type:   "tool",
					Tool:   "call_mcp_tool",
					CallID: "call_old_2",
					State: &ToolState{
						Status: "completed",
						Input:  map[string]interface{}{},
					},
				},
			},
		},
	}
	if !hydrateAgyTranscriptEditParts(convID, turns) {
		t.Fatal("expected hydrateAgyTranscriptEditParts to hydrate call_mcp_tool part")
	}
	hydrated := turns[0].Parts[0]
	if hydrated.State.Title != "work-local-store:store_local_media_upload" || hydrated.State.Input["ServerName"] != "work-local-store" {
		t.Fatalf("unexpected hydrated part: title=%q input=%+v", hydrated.State.Title, hydrated.State.Input)
	}
	// Second pass must be a no-op once hydrated.
	if hydrateAgyTranscriptEditParts(convID, turns) {
		t.Fatal("expected second hydrateAgyTranscriptEditParts call to be a no-op")
	}
}

func TestAgyDuplicateDoneReplayPreservesOriginalEndTimeAndOutput(t *testing.T) {
	tr := NewTurnTranslator("ses_1", string(RuntimeAntigravity), "msg_replay_1", "msg_u_1", "antigravity", "gemini-4-neon-xhigh", "build", "conv-replay-1")
	tr.FeedLine(`{"event":"init","conversation_id":"conv-replay-1","init":{"model":"gemini-4-neon-xhigh"}}`)
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"conv-replay-1","step_index":5,"state":"ACTIVE","step_type":"tool","tool_name":"call_mcp_tool","tool_info":{"name":"call_mcp_tool","parameters":{"ServerName":"hoxi-browser","ToolName":"hoxi_browser"}}}}`)
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"conv-replay-1","step_index":5,"state":"DONE","step_type":"tool","duration_seconds":1.2,"tool_name":"call_mcp_tool","tool_info":{"name":"call_mcp_tool","parameters":{"ServerName":"hoxi-browser","ToolName":"hoxi_browser"},"output":"{\"ok\":true}"}}}`)

	first, ok := tr.Part("prt_msg_replay_1_tool_5")
	if !ok || first.State == nil || first.State.Time == nil || first.State.Time.End == 0 {
		t.Fatalf("expected settled part with end time, got %+v", first)
	}
	origEnd := first.State.Time.End
	// Simulate a late replay 60 seconds later with duration_seconds=0 and empty output.
	tr.partsByID["prt_msg_replay_1_tool_5"].State.Time.End = origEnd - 60_000
	expectedEnd := tr.partsByID["prt_msg_replay_1_tool_5"].State.Time.End

	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"conv-replay-1","step_index":5,"state":"DONE","step_type":"tool","tool_name":"call_mcp_tool","tool_info":{"name":"call_mcp_tool","parameters":{"ServerName":"hoxi-browser","ToolName":"hoxi_browser"},"output":""}}}`)

	replayed, _ := tr.Part("prt_msg_replay_1_tool_5")
	if replayed.State.Time.End != expectedEnd {
		t.Fatalf("duplicate DONE replay overwrote Time.End: got %d, want %d", replayed.State.Time.End, expectedEnd)
	}
	if replayed.State.Output != `{"ok":true}` {
		t.Fatalf("duplicate DONE replay wiped Output: got %q", replayed.State.Output)
	}
}
