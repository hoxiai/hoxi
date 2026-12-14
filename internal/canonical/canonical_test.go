package canonical

import "testing"

func TestAppendMessageAndMutatingClassification(t *testing.T) {
	var msgs []Message
	msgs = AppendMessage(msgs, "user", []ContentBlock{{Type: "text", Text: "first"}})
	msgs = AppendMessage(msgs, "user", []ContentBlock{{Type: "text", Text: "second"}})
	msgs = AppendMessage(msgs, "assistant", []ContentBlock{{Type: "text", Text: "reply"}})

	if len(msgs) != 2 || len(msgs[0].Content) != 2 {
		t.Fatalf("expected consecutive same-role blocks to merge into 2 messages, got %+v", msgs)
	}

	// Trailing tool_result user message must stay separate from a following plain user/steer message.
	var withTool []Message
	withTool = AppendMessage(withTool, "user", []ContentBlock{{Type: "text", Text: "run"}})
	withTool = AppendMessage(withTool, "assistant", []ContentBlock{{Type: "tool_use", ID: "c1", Name: "bash"}})
	withTool = AppendMessage(withTool, "user", []ContentBlock{{Type: "tool_result", ToolUseID: "c1", Text: "ok"}})
	withTool = AppendMessage(withTool, "user", []ContentBlock{{Type: "text", Text: "steer pause"}})
	if len(withTool) != 4 || len(withTool[2].Content) != 1 || len(withTool[3].Content) != 1 {
		t.Fatalf("expected plain user turn after tool_result to remain a separate message, got %+v", withTool)
	}

	if IsMutatingToolCall("plan_consent", nil) {
		t.Fatalf("expected plan_consent to be non-mutating")
	}
	for _, act := range []string{"context", "search", "inspect", "callers", "callees", "impact", "refresh"} {
		if IsMutatingToolCall("hoxi_code_index", map[string]any{"action": act}) {
			t.Fatalf("expected hoxi_code_index (%s) to be non-mutating", act)
		}
	}
	for _, roAct := range []string{"output", "list"} {
		if IsMutatingToolCall("bash", map[string]any{"action": roAct}) {
			t.Fatalf("expected bash (%s) to be non-mutating", roAct)
		}
	}
	if !IsMutatingToolCall("bash", map[string]any{"command": "echo hi"}) {
		t.Fatalf("expected bash command execution to be mutating")
	}
	if IsMutatingToolCall("hoxi_data", map[string]any{"action": "sql_query", "query": "SELECT id FROM users LIMIT 5"}) {
		t.Fatalf("expected read-only SELECT via hoxi_data to be non-mutating")
	}
	if !IsMutatingToolCall("hoxi_data", map[string]any{"action": "sql_query", "query": "UPDATE users SET active = false"}) {
		t.Fatalf("expected UPDATE via hoxi_data to be mutating")
	}
	if IsMutatingToolCall("hoxi_data", map[string]any{"action": "ssh_exec", "command": "uptime"}) {
		t.Fatalf("expected read-only uptime via hoxi_data ssh_exec to be non-mutating")
	}
	if !IsMutatingToolCall("hoxi_data", map[string]any{"action": "ssh_exec", "command": "systemctl restart nginx"}) {
		t.Fatalf("expected service restart via hoxi_data ssh_exec to be mutating")
	}
	if IsMutatingToolCall("hoxi_data", map[string]any{"action": "ssh_read_file", "path": "/var/log/nginx/error.log"}) {
		t.Fatalf("expected safe ssh_read_file via hoxi_data to be non-mutating")
	}
	if !IsMutatingToolCall("hoxi_data", map[string]any{"action": "ssh_read_file", "path": "/etc/shadow"}) {
		t.Fatalf("expected sensitive ssh_read_file via hoxi_data to be mutating")
	}
	if IsMutatingToolCall("hoxi_data", map[string]any{"action": "ssh_list_forwards"}) {
		t.Fatalf("expected ssh_list_forwards via hoxi_data to be non-mutating")
	}
	if !IsMutatingToolCall("hoxi_data", map[string]any{"action": "ssh_forward_port", "remotePort": 3000}) {
		t.Fatalf("expected ssh_forward_port via hoxi_data to be mutating")
	}
	if !IsMutatingToolCall("edit", map[string]any{"filePath": "main.go"}) {
		t.Fatalf("expected edit to be mutating")
	}
}

func TestReasoningAffinityInvariants(t *testing.T) {
	meta := map[string]any{
		"signature":  "sig_abc123",
		"providerID": "anthropic",
		"modelID":    "claude-sonnet-4-5",
	}
	sig, keep := KeepReasoningAffinity("anthropic", "claude-sonnet-4-5", "thinking...", meta, "anthropic", "claude-sonnet-4-5")
	if !keep || sig != "sig_abc123" {
		t.Fatalf("expected same provider/model reasoning block to retain signature, got keep=%v sig=%q", keep, sig)
	}

	if _, keepSwitch := KeepReasoningAffinity("anthropic", "claude-sonnet-4-5", "thinking...", meta, "openai", "gpt-5"); keepSwitch {
		t.Fatalf("expected model switch to strip private reasoning block")
	}
}
