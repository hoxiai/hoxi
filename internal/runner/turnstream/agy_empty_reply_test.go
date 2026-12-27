package turnstream

import (
	"strings"
	"testing"
)

func TestAgyWhitespaceDeltaDoesNotBlockResultResponseBackfill(t *testing.T) {
	t.Parallel()

	tr := NewTurnTranslator("ses_agy_ws", string(RuntimeAntigravity), "msg_a_ws", "msg_u_ws", "antigravity", "gemini-4-neon-xhigh", "build", "conv-ws")
	_ = tr.FeedLine(`{"conversation_id":"conv-ws","event":"step_update","step_update":{"conversation_id":"conv-ws","state":"ACTIVE","step_index":1,"step_type":"agent_response","text_delta":"\n"}}`)
	_ = tr.FeedLine(`{"conversation_id":"conv-ws","event":"step_update","step_update":{"conversation_id":"conv-ws","state":"DONE","step_index":1,"step_type":"agent_response","text_delta":"\n"}}`)

	resultLine := `{"conversation_id":"conv-ws","event":"result","result":{"conversation_id":"conv-ws","response":"Actual answer","status":"DONE"}}`
	if tr.IsEmptyAgyFinalResult(resultLine) {
		t.Fatal("non-empty result.response must not be treated as an empty final result")
	}
	_ = tr.FeedLine(resultLine)

	finalPart, ok := tr.Part("prt_msg_a_ws_text_final")
	if !ok || finalPart == nil || finalPart.Text != "Actual answer" {
		t.Fatalf("expected result.response backfilled into text_final, got %+v", finalPart)
	}
	wsPart, ok := tr.Part("prt_msg_a_ws_text_1")
	if !ok || wsPart == nil || wsPart.Text != "" {
		t.Fatalf("expected whitespace-only text part cleared on backfill, got %+v", wsPart)
	}
	if tr.MsgInfo.Finish != "stop" || tr.MsgInfo.Error != nil {
		t.Fatalf("expected clean stop finish, got finish=%q err=%+v", tr.MsgInfo.Finish, tr.MsgInfo.Error)
	}
}

func TestAgyWhitespaceDeltaAfterTransitionalTextBackfillsDistinctResultResponse(t *testing.T) {
	t.Parallel()

	// Distinct result.response after transitional text + tool + whitespace step should backfill.
	tr := NewTurnTranslator("ses_agy_tr_fill", string(RuntimeAntigravity), "msg_a_tf", "msg_u_tf", "antigravity", "gemini-4-neon-xhigh", "build", "conv-tf")
	_ = tr.FeedLine(`{"conversation_id":"conv-tf","event":"step_update","step_update":{"conversation_id":"conv-tf","state":"DONE","step_index":1,"step_type":"agent_response","text_delta":"Checking files."}}`)
	_ = tr.FeedLine(`{"conversation_id":"conv-tf","event":"step_update","step_update":{"conversation_id":"conv-tf","state":"DONE","step_index":2,"step_type":"tool","tool_name":"read_file","tool_info":{"name":"read_file","output":"ok"}}}`)
	_ = tr.FeedLine(`{"conversation_id":"conv-tf","event":"step_update","step_update":{"conversation_id":"conv-tf","state":"DONE","step_index":3,"step_type":"agent_response","text_delta":"\n"}}`)
	_ = tr.FeedLine(`{"conversation_id":"conv-tf","event":"result","result":{"conversation_id":"conv-tf","response":"All done!","status":"DONE"}}`)

	finalPart, ok := tr.Part("prt_msg_a_tf_text_final")
	if !ok || finalPart == nil || finalPart.Text != "All done!" {
		t.Fatalf("expected distinct result.response backfilled, got %+v", finalPart)
	}

	// Repeating the transitional text in result.response must not duplicate it.
	trDup := NewTurnTranslator("ses_agy_tr_dup", string(RuntimeAntigravity), "msg_a_td", "msg_u_td", "antigravity", "gemini-4-neon-xhigh", "build", "conv-td")
	_ = trDup.FeedLine(`{"conversation_id":"conv-td","event":"step_update","step_update":{"conversation_id":"conv-td","state":"DONE","step_index":1,"step_type":"agent_response","text_delta":"All done!"}}`)
	_ = trDup.FeedLine(`{"conversation_id":"conv-td","event":"step_update","step_update":{"conversation_id":"conv-td","state":"DONE","step_index":2,"step_type":"tool","tool_name":"update_steps","tool_info":{"name":"update_steps","output":"OK"}}}`)
	_ = trDup.FeedLine(`{"conversation_id":"conv-td","event":"result","result":{"conversation_id":"conv-td","response":"All done!","status":"DONE"}}`)

	if dup, ok := trDup.Part("prt_msg_a_td_text_final"); ok && dup != nil {
		t.Fatalf("did not expect duplicate text_final when result.response matches existing text, got %+v", dup)
	}
}

func TestAgyIsEmptyFinalResultClassification(t *testing.T) {
	t.Parallel()

	emptyResult := `{"conversation_id":"conv-1","event":"result","result":{"conversation_id":"conv-1","response":"","status":"DONE"}}`
	wsResult := `{"conversation_id":"conv-1","event":"result","result":{"conversation_id":"conv-1","response":"\n\n","status":"DONE"}}`

	// 1. Real incident: tools + thinking + whitespace-only agent_response + empty DONE result.
	trIncident := NewTurnTranslator("ses_1", string(RuntimeAntigravity), "msg_1", "msg_u_1", "antigravity", "gemini-4-neon-xhigh", "build", "conv-1")
	_ = trIncident.FeedLine(`{"conversation_id":"conv-1","event":"step_update","step_update":{"conversation_id":"conv-1","state":"DONE","step_index":1,"step_type":"tool","tool_name":"read_file","tool_info":{"name":"read_file","output":"schema"}}}`)
	_ = trIncident.FeedLine(`{"conversation_id":"conv-1","event":"step_update","step_update":{"conversation_id":"conv-1","state":"ACTIVE","step_index":2,"step_type":"agent_response","thinking_delta":"Analyzing schema...","text_delta":"\n"}}`)
	_ = trIncident.FeedLine(`{"conversation_id":"conv-1","event":"step_update","step_update":{"conversation_id":"conv-1","state":"DONE","step_index":2,"step_type":"agent_response","text_delta":"\n"}}`)
	if !trIncident.IsEmptyAgyFinalResult(emptyResult) {
		t.Fatal("expected whitespace-only final response after tools to be classified as empty")
	}
	if !trIncident.IsEmptyAgyFinalResult(wsResult) {
		t.Fatal("expected whitespace result.response to be classified as empty")
	}

	// 2. Transitional text + tool + trailing empty agent_response + empty DONE result.
	trTrans := NewTurnTranslator("ses_2", string(RuntimeAntigravity), "msg_2", "msg_u_2", "antigravity", "gemini-4-neon-xhigh", "build", "conv-1")
	_ = trTrans.FeedLine(`{"conversation_id":"conv-1","event":"step_update","step_update":{"conversation_id":"conv-1","state":"DONE","step_index":1,"step_type":"agent_response","text_delta":"Checking files..."}}`)
	_ = trTrans.FeedLine(`{"conversation_id":"conv-1","event":"step_update","step_update":{"conversation_id":"conv-1","state":"DONE","step_index":2,"step_type":"tool","tool_name":"read_file","tool_info":{"name":"read_file","output":"ok"}}}`)
	_ = trTrans.FeedLine(`{"conversation_id":"conv-1","event":"step_update","step_update":{"conversation_id":"conv-1","state":"DONE","step_index":3,"step_type":"agent_response","thinking_delta":"Planning..."}}`)
	if !trTrans.IsEmptyAgyFinalResult(emptyResult) {
		t.Fatal("expected trailing empty agent_response after transitional text and tool to be classified as empty")
	}

	// 3. Zero tools, thinking only + empty DONE result.
	trNoTool := NewTurnTranslator("ses_3", string(RuntimeAntigravity), "msg_3", "msg_u_3", "antigravity", "gemini-4-neon-xhigh", "build", "conv-1")
	_ = trNoTool.FeedLine(`{"conversation_id":"conv-1","event":"step_update","step_update":{"conversation_id":"conv-1","state":"DONE","step_index":1,"step_type":"agent_response","thinking_delta":"Thinking deeply"}}`)
	if !trNoTool.IsEmptyAgyFinalResult(emptyResult) {
		t.Fatal("expected thinking-only turn with empty result to be classified as empty")
	}

	// 4. Negative: visible text + trailing tool (no trailing empty agent_response) is NOT empty.
	trTrailingTool := NewTurnTranslator("ses_4", string(RuntimeAntigravity), "msg_4", "msg_u_4", "antigravity", "gemini-4-neon-xhigh", "build", "conv-1")
	_ = trTrailingTool.FeedLine(`{"conversation_id":"conv-1","event":"step_update","step_update":{"conversation_id":"conv-1","state":"DONE","step_index":1,"step_type":"agent_response","text_delta":"Delegating."}}`)
	_ = trTrailingTool.FeedLine(`{"conversation_id":"conv-1","event":"step_update","step_update":{"conversation_id":"conv-1","state":"DONE","step_index":2,"step_type":"tool","tool_name":"read_file","tool_info":{"name":"read_file","output":"ok"}}}`)
	if trTrailingTool.IsEmptyAgyFinalResult(emptyResult) {
		t.Fatal("turn with visible text and trailing tool without an empty trailing agent_response must not be classified as empty")
	}

	// 5. Negative: streamed visible text without DONE is NOT empty.
	trActiveText := NewTurnTranslator("ses_5", string(RuntimeAntigravity), "msg_5", "msg_u_5", "antigravity", "gemini-4-neon-xhigh", "build", "conv-1")
	_ = trActiveText.FeedLine(`{"conversation_id":"conv-1","event":"step_update","step_update":{"conversation_id":"conv-1","state":"ACTIVE","step_index":1,"step_type":"agent_response","text_delta":"Here is the answer"}}`)
	if trActiveText.IsEmptyAgyFinalResult(emptyResult) {
		t.Fatal("turn with visible active text must not be classified as empty")
	}

	// 6. Negative: denied_actions, ERROR status, foreign conversation, or waiting subagent.
	if trIncident.IsEmptyAgyFinalResult(`{"conversation_id":"conv-1","event":"result","result":{"conversation_id":"conv-1","denied_actions":[{"action":"read_file","display_name":"ReadFile"}],"response":"","status":"DONE"}}`) {
		t.Fatal("denied_actions result must not be classified as empty reply")
	}
	if trIncident.IsEmptyAgyFinalResult(`{"conversation_id":"conv-1","event":"result","result":{"conversation_id":"conv-1","error":"EOF","response":"","status":"ERROR"}}`) {
		t.Fatal("ERROR result must not be classified as empty reply")
	}
	if trIncident.IsEmptyAgyFinalResult(`{"conversation_id":"conv-other","event":"result","result":{"conversation_id":"conv-other","response":"","status":"DONE"}}`) {
		t.Fatal("foreign conversation result must not be classified as empty reply")
	}

	trWaitingSub := NewTurnTranslator("ses_6", string(RuntimeAntigravity), "msg_6", "msg_u_6", "antigravity", "gemini-4-neon-xhigh", "build", "conv-1")
	_ = trWaitingSub.FeedLine(`{"conversation_id":"conv-1","event":"step_update","step_update":{"conversation_id":"conv-1","state":"DONE","step_index":1,"step_type":"tool","tool_name":"invoke_subagent","subagent_info":{"subagents":[{"role":"Worker","conversation_id":"sub-1"}]}}}`)
	if trWaitingSub.IsEmptyAgyFinalResult(emptyResult) {
		t.Fatal("turn with waiting subagents must not be classified as empty reply")
	}
}

func TestAgyFinishEmptyResultEmitsNonReplayableRunnerErrorAndClearsWhitespace(t *testing.T) {
	t.Parallel()

	tr := NewTurnTranslator("ses_empty", string(RuntimeAntigravity), "msg_a_empty", "msg_u_empty", "antigravity", "gemini-4-neon-xhigh", "build", "conv-empty")
	_ = tr.FeedLine(`{"conversation_id":"conv-empty","event":"step_update","step_update":{"conversation_id":"conv-empty","state":"DONE","step_index":1,"step_type":"agent_response","thinking_delta":"Deep thoughts","text_delta":"\n\n"}}`)

	evts := tr.FinishEmptyAgyResult(`{"conversation_id":"conv-empty","event":"result","result":{"conversation_id":"conv-empty","response":"","status":"DONE","usage":{"input_tokens":100,"output_tokens":50,"thinking_tokens":45,"total_tokens":150}}}`, true)

	if !tr.IsTurnFinished() {
		t.Fatal("expected turnFinished=true")
	}
	if tr.MsgInfo.Finish != "error" || tr.MsgInfo.Error == nil || tr.MsgInfo.Error.Data == nil {
		t.Fatalf("expected error finish with MessageError, got finish=%q err=%+v", tr.MsgInfo.Finish, tr.MsgInfo.Error)
	}
	if tr.MsgInfo.Error.Name != "RunnerError" || tr.MsgInfo.Error.Data.Kind != "no_turn_replay" || tr.MsgInfo.Error.Data.IsRetryable {
		t.Fatalf("expected non-retryable no_turn_replay RunnerError, got %+v", tr.MsgInfo.Error)
	}
	if !strings.Contains(tr.MsgInfo.Error.Data.Message, "after retry") {
		t.Fatalf("expected retried error message, got %q", tr.MsgInfo.Error.Data.Message)
	}
	if tr.MsgInfo.Tokens == nil || tr.MsgInfo.Tokens.Total != 150 {
		t.Fatalf("expected usage preserved on empty result, got %+v", tr.MsgInfo.Tokens)
	}
	wsPart, _ := tr.Part("prt_msg_a_empty_text_1")
	if wsPart == nil || wsPart.Text != "" {
		t.Fatalf("expected whitespace-only text part cleared, got %+v", wsPart)
	}

	var sawError, sawIdleStatus, sawSessionIdle bool
	for _, evt := range evts {
		switch evt.Type {
		case "session.error":
			sawError = true
		case "session.status":
			if st, ok := evt.Properties["status"].(SessionStatus); ok && st.Type == "idle" {
				sawIdleStatus = true
			}
		case "session.idle":
			sawSessionIdle = true
		}
	}
	if !sawError || !sawIdleStatus || sawSessionIdle {
		t.Fatalf("expected session.error + idle status without session.idle, got error=%v idleStatus=%v sessionIdle=%v", sawError, sawIdleStatus, sawSessionIdle)
	}
}

func TestGeminiAndClaudeWhitespaceDeltaDoesNotBlockResultBackfill(t *testing.T) {
	t.Parallel()

	trGem := NewTurnTranslator("ses_gem_ws", string(RuntimeGeminiCLI), "msg_a_gem", "msg_u_gem", "gemini-cli", "gemini-2.5-pro", "build", "gem-1")
	_ = trGem.FeedLine(`{"type":"message","role":"assistant","content":"\n\n","delta":true}`)
	_ = trGem.FeedLine(`{"type":"result","status":"success","response":"Gemini final answer"}`)
	if p, ok := trGem.Part("prt_msg_a_gem_text_final"); !ok || p == nil || p.Text != "Gemini final answer" {
		t.Fatalf("expected Gemini result response backfilled after whitespace delta, got %+v", p)
	}

	trClaude := NewTurnTranslator("ses_cld_ws", string(RuntimeClaudeCode), "msg_a_cld", "msg_u_cld", "claude-code", "claude-sonnet-4-6", "build", "cld-1")
	_ = trClaude.FeedLine(`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"\n"}}}`)
	_ = trClaude.FeedLine(`{"type":"result","subtype":"success","is_error":false,"result":"Claude final answer"}`)
	if p, ok := trClaude.Part("prt_msg_a_cld_text_final"); !ok || p == nil || p.Text != "Claude final answer" {
		t.Fatalf("expected Claude result response backfilled after whitespace delta, got %+v", p)
	}
}
