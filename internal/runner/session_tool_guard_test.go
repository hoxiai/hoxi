package runner

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestSessionDeniedToolReason(t *testing.T) {
	rec := SessionRecord{
		DeniedTools: normalizeDeniedTools([]string{
			"hoxi_computer",
			"hoxi_browser:write",
			"hoxi_schedule:write",
			"hoxi_remote",
			"hoxi_data",
			"mcp:publish",
		}),
	}

	if _, denied := sessionDeniedToolReason(rec, "hoxi_computer", map[string]interface{}{"action": "screenshot"}); !denied {
		t.Fatal("expected hoxi_computer to be denied")
	}
	if _, denied := sessionDeniedToolReason(rec, "hoxi_browser", map[string]interface{}{"action": "snapshot"}); denied {
		t.Fatal("expected readonly hoxi_browser snapshot to be allowed when only write is denied")
	}
	if _, denied := sessionDeniedToolReason(rec, "hoxi_browser", map[string]interface{}{"action": "click"}); !denied {
		t.Fatal("expected interactive hoxi_browser click to be denied")
	}
	if _, denied := sessionDeniedToolReason(rec, "hoxi_schedule", map[string]interface{}{"action": "list"}); denied {
		t.Fatal("expected readonly hoxi_schedule list to be allowed")
	}
	if _, denied := sessionDeniedToolReason(rec, "hoxi_schedule", map[string]interface{}{"action": "create"}); !denied {
		t.Fatal("expected hoxi_schedule create to be denied")
	}
	if _, denied := sessionDeniedToolReason(rec, "mcp_call_tool", map[string]interface{}{"tool": "commerce.draft.publish"}); !denied {
		t.Fatal("expected high-risk MCP publish tool to be denied")
	}
	if _, denied := sessionDeniedToolReason(rec, "mcp_call_tool", map[string]interface{}{"ToolName": "commerce.draft.publish"}); !denied {
		t.Fatal("expected high-risk MCP publish tool with PascalCase ToolName to be denied")
	}
	if _, denied := sessionDeniedToolReason(rec, "mcp_call_tool", map[string]interface{}{"tool": "commerce.catalog.list"}); denied {
		t.Fatal("expected catalog list MCP tool to be allowed")
	}
	recAgy := SessionRecord{DeniedTools: normalizeDeniedTools([]string{"manage_subagents:kill", "hoxi_browser:write"})}
	if _, denied := sessionDeniedToolReason(recAgy, "manage_subagents", map[string]interface{}{"Action": "kill"}); !denied {
		t.Fatal("expected PascalCase Action=kill to match manage_subagents:kill rule")
	}
	if _, denied := sessionDeniedToolReason(recAgy, "manage_subagents", map[string]interface{}{"Action": "list"}); denied {
		t.Fatal("expected PascalCase Action=list to be allowed under manage_subagents:kill rule")
	}
	if _, denied := sessionDeniedToolReason(recAgy, "hoxi_browser", map[string]interface{}{"Action": "snapshot"}); denied {
		t.Fatal("expected PascalCase Action=snapshot to be allowed under hoxi_browser:write rule")
	}
	if _, denied := sessionDeniedToolReason(recAgy, "hoxi_browser", map[string]interface{}{"Action": "click"}); !denied {
		t.Fatal("expected PascalCase Action=click to be denied under hoxi_browser:write rule")
	}

	recReadOnlyMCP := SessionRecord{
		DeniedTools: normalizeDeniedTools([]string{"mcp:write", "mcp:publish"}),
	}
	for _, allowed := range []struct {
		tool string
		args map[string]interface{}
	}{
		{"mcp_call_tool", map[string]interface{}{"tool": "commerce.order.overview"}},
		{"mcp_call_tool", map[string]interface{}{"tool": "commerce.store.status"}},
		{"mcp_call_tool", map[string]interface{}{"tool": "mediaapp_list_models"}},
		{"mcp_call_tool", map[string]interface{}{"tool": "mediaapp_inspect_media", "arguments": map[string]interface{}{"filePath": "a.mp4"}}},
		{"mcp_call_tool", map[string]interface{}{"tool": "mediaapp_describe_tool"}},
		{"mcp_call_tool", map[string]interface{}{"tool": "app_status", "arguments": map[string]interface{}{"action": "get"}}},
		{"mcp__work-local-app__app_get_job", map[string]interface{}{"id": "job_1"}},
		{"mcp_list_tools", map[string]interface{}{"server": "work-local-app"}},
	} {
		if reason, denied := sessionDeniedToolReason(recReadOnlyMCP, allowed.tool, allowed.args); denied {
			t.Fatalf("expected read-only MCP call %s (%+v) to be allowed, got denied: %s", allowed.tool, allowed.args, reason)
		}
	}
	for _, blocked := range []struct {
		tool string
		args map[string]interface{}
	}{
		{"mcp_call_tool", map[string]interface{}{"tool": "mediaapp_create_edit_job"}},
		{"mcp_call_tool", map[string]interface{}{"tool": "mediaapp_patch_plan"}},
		{"mcp_call_tool", map[string]interface{}{"tool": "commerce.product.intake_draft"}},
		{"mcp_call_tool", map[string]interface{}{"tool": "commerce.draft.publish"}},
		{"mcp_call_tool", map[string]interface{}{"tool": "mediaapp_analyze_project"}},
		{"mcp_call_tool", map[string]interface{}{"tool": "opaque_custom_action"}},
		{"mcp_call_tool", map[string]interface{}{}},
		{"mcp_call_tool", map[string]interface{}{"tool": "app_status", "arguments": map[string]interface{}{"action": "delete"}}},
		{"mcp_call_tool", map[string]interface{}{"tool": "app_status", "arguments": map[string]interface{}{"action": "get", "Action": "delete"}}},
		{"mcp_call_tool", map[string]interface{}{"tool": "app_status", "arguments": map[string]interface{}{"action": "get"}, "Arguments": map[string]interface{}{"action": "delete"}}},
		{"mcp__work-local-app__app_start_job", map[string]interface{}{}},
		{"mcp__work-local-app__app_status", map[string]interface{}{"action": "update"}},
	} {
		if _, denied := sessionDeniedToolReason(recReadOnlyMCP, blocked.tool, blocked.args); !denied {
			t.Fatalf("expected mutating/unverified MCP call %s (%+v) to be denied under mcp:write", blocked.tool, blocked.args)
		}
	}
}

func TestClaudeAndGeminiHooksEnforceSessionDeniedTools(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	svc := NewService(dir, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeAuto})

	deniedRules := normalizeDeniedTools([]string{
		"hoxi_computer",
		"hoxi_browser:write",
		"mcp:publish",
		"bash",
		"run_shell_command",
	})
	parent := SessionRecord{
		ID:           "ses_denied_parent",
		Runtime:      string(RuntimeClaudeCode),
		ProjectDir:   dir,
		WorktreePath: dir,
		DeniedTools:  deniedRules,
	}
	// Child sessions have empty PathScope and inherit DeniedTools from parent.
	claudeRec := SessionRecord{
		ID:           "ses_denied_claude",
		ParentID:     parent.ID,
		Subagent:     true,
		Runtime:      string(RuntimeClaudeCode),
		ExternalID:   "cc-denied-1",
		ProjectDir:   dir,
		WorktreePath: dir,
	}
	geminiRec := SessionRecord{
		ID:           "ses_denied_gemini",
		ParentID:     parent.ID,
		Subagent:     true,
		Runtime:      string(RuntimeGeminiCLI),
		ExternalID:   "gem-denied-1",
		ProjectDir:   dir,
		WorktreePath: dir,
	}
	for _, r := range []SessionRecord{parent, claudeRec, geminiRec} {
		if err := svc.store.Put(r); err != nil {
			t.Fatal(err)
		}
	}

	req := httptest.NewRequest(http.MethodPost, "/", nil)

	// Claude Code: denied tools must be blocked even without PathScope, including in plan mode and for Bash/MCP.
	ccCred := hookCredential{runtime: string(RuntimeClaudeCode), sessionID: claudeRec.ID, messageID: "msg_cc_1"}
	ccDeniedCases := []struct {
		name  string
		mode  string
		tool  string
		input string
	}{
		{"bash in acceptEdits", "acceptEdits", "Bash", `{"command":"git status"}`},
		{"hoxi_computer in plan", "plan", "hoxi_computer", `{"action":"screenshot"}`},
		{"hoxi_browser write", "acceptEdits", "hoxi_browser", `{"action":"click"}`},
		{"mcp prefixed hoxi_browser write", "acceptEdits", "mcp__hoxi__hoxi_browser", `{"action":"click"}`},
		{"mcp prefixed hoxi_computer", "acceptEdits", "mcp__hoxi__hoxi_computer", `{"action":"screenshot"}`},
		{"mcp publish", "acceptEdits", "mcp__shop__publish_listing", `{}`},
	}
	for _, tc := range ccDeniedCases {
		p := claudeHookPayload{
			SessionID:      "cc-denied-1",
			Cwd:            dir,
			PermissionMode: tc.mode,
			HookEventName:  "PreToolUse",
			ToolName:       tc.tool,
			ToolUseID:      "tu_" + tc.name,
			rawInput:       json.RawMessage(tc.input),
		}
		decision, reason := svc.decideClaudeHookCall(req, ccCred, p)
		if decision != "deny" || reason == "" {
			t.Fatalf("claude %s: expected deny with reason, got (%q, %q)", tc.name, decision, reason)
		}
	}
	// Non-denied read tool still passes through on Claude.
	ccAllowed := claudeHookPayload{
		SessionID:      "cc-denied-1",
		Cwd:            dir,
		PermissionMode: "acceptEdits",
		HookEventName:  "PreToolUse",
		ToolName:       "Read",
		ToolUseID:      "tu_read_ok",
		rawInput:       json.RawMessage(`{"file_path":"README.md"}`),
	}
	if decision, reason := svc.decideClaudeHookCall(req, ccCred, ccAllowed); decision == "deny" {
		t.Fatalf("claude Read should not be denied by DeniedTools, got (%q, %q)", decision, reason)
	}

	// Gemini CLI: denied tools must be blocked even without PathScope.
	gemCred := hookCredential{runtime: string(RuntimeGeminiCLI), sessionID: geminiRec.ID, messageID: "msg_gem_1"}
	gemDeniedCases := []struct {
		name  string
		tool  string
		input string
	}{
		{"run_shell_command", "run_shell_command", `{"command":"git status"}`},
		{"hoxi_computer", "hoxi_computer", `{"action":"screenshot"}`},
		{"hoxi_browser write", "hoxi_browser", `{"action":"click"}`},
		{"mcp publish", "mcp__shop__publish_listing", `{}`},
	}
	for _, tc := range gemDeniedCases {
		p := geminiHookPayload{
			SessionID:     "gem-denied-1",
			Cwd:           dir,
			HookEventName: "BeforeTool",
			ToolName:      tc.tool,
			ToolUseID:     "tu_" + tc.name,
			ToolInput:     json.RawMessage(tc.input),
		}
		decision, reason := svc.decideGeminiHookCall(req, gemCred, p)
		if decision != "deny" || reason == "" {
			t.Fatalf("gemini %s: expected deny with reason, got (%q, %q)", tc.name, decision, reason)
		}
	}
	gemAllowed := geminiHookPayload{
		SessionID:     "gem-denied-1",
		Cwd:           dir,
		HookEventName: "BeforeTool",
		ToolName:      "read_file",
		ToolUseID:     "tu_gem_read_ok",
		ToolInput:     json.RawMessage(`{"file_path":"README.md"}`),
	}
	if decision, reason := svc.decideGeminiHookCall(req, gemCred, gemAllowed); decision != "allow" {
		t.Fatalf("gemini read_file should be allowed, got (%q, %q)", decision, reason)
	}

	// OpenCode permission item enforcement helper catches DeniedTools too.
	ocDeniedItem := map[string]interface{}{
		"permission": "tool",
		"patterns":   []interface{}{"mcp__shop__publish_listing"},
		"metadata":   map[string]interface{}{"tool": "mcp__shop__publish_listing"},
	}
	if reason, denied := sessionOpenCodeDeniedToolReason(parent, ocDeniedItem); !denied || !strings.Contains(reason, "publish") {
		t.Fatalf("expected OpenCode mcp publish item denied, got (%v, %q)", denied, reason)
	}
	ocMapArgsItem := map[string]interface{}{
		"permission": "hoxi_browser",
		"metadata":   map[string]interface{}{"tool": "hoxi_browser", "args": map[string]interface{}{"action": "click"}},
	}
	if _, denied := sessionOpenCodeDeniedToolReason(parent, ocMapArgsItem); !denied {
		t.Fatal("expected OpenCode hoxi_browser write with map args to be denied")
	}
	ocMapArgsReadOnly := map[string]interface{}{
		"permission": "hoxi_browser",
		"metadata":   map[string]interface{}{"tool": "hoxi_browser", "args": map[string]interface{}{"action": "snapshot"}},
	}
	if reason, denied := sessionOpenCodeDeniedToolReason(parent, ocMapArgsReadOnly); denied {
		t.Fatalf("expected OpenCode readonly hoxi_browser snapshot with map args allowed, got deny: %q", reason)
	}
}

func TestSessionDeniedToolReasonFoldedKeysAndComputerBatch(t *testing.T) {
	t.Parallel()

	// 1. Folded uppercase/mixed-case action keys cannot bypass tool:action or tool:write rules.
	recActions := SessionRecord{
		DeniedTools: normalizeDeniedTools([]string{
			"hoxi_computer:click",
			"hoxi_browser:click",
		}),
	}
	for _, tc := range []struct {
		name string
		tool string
		args map[string]interface{}
	}{
		{"hoxi_computer uppercase ACTION click", "hoxi_computer", map[string]interface{}{"ACTION": "click"}},
		{"hoxi_computer mixed-case aCtIoN click", "hoxi_computer", map[string]interface{}{"aCtIoN": "CLICK"}},
		{"hoxi_computer call_mcp_tool ACTION click", "call_mcp_tool", map[string]interface{}{
			"ServerName": "hoxi-computer", "ToolName": "hoxi_computer",
			"Arguments": map[string]interface{}{"ACTION": "click"},
		}},
		{"hoxi_computer colliding action keys fail closed", "hoxi_computer", map[string]interface{}{"action": "status", "ACTION": "click"}},
		{"hoxi_browser uppercase ACTION click", "hoxi_browser", map[string]interface{}{"ACTION": "click"}},
		{"hoxi_browser colliding action keys fail closed", "hoxi_browser", map[string]interface{}{"action": "snapshot", "ACTION": "click"}},
		{"hoxi_browser batch with uppercase ACTION click", "hoxi_browser", map[string]interface{}{
			"action": "batch",
			"steps":  []interface{}{map[string]interface{}{"ACTION": "click", "selector": "@e1"}},
		}},
	} {
		if _, denied := sessionDeniedToolReason(recActions, tc.tool, tc.args); !denied {
			t.Errorf("%s: expected deny, got allow", tc.name)
		}
	}
	if _, denied := sessionDeniedToolReason(recActions, "hoxi_computer", map[string]interface{}{"ACTION": "status"}); denied {
		t.Error("expected hoxi_computer ACTION=status to remain allowed when only click is denied")
	}
	if _, denied := sessionDeniedToolReason(recActions, "hoxi_browser", map[string]interface{}{"ACTION": "snapshot"}); denied {
		t.Error("expected hoxi_browser ACTION=snapshot to remain allowed when only click is denied")
	}
	// OpenCode permission item helper also catches uppercase ACTION without clobbering it.
	ocUpperClick := map[string]interface{}{
		"permission": "hoxi_browser",
		"metadata":   map[string]interface{}{"tool": "hoxi_browser", "action": "snapshot", "args": map[string]interface{}{"ACTION": "click"}},
	}
	if _, denied := sessionOpenCodeDeniedToolReason(recActions, ocUpperClick); !denied {
		t.Error("expected OpenCode hoxi_browser with ACTION=click to be denied")
	}

	// 2. hoxi_computer batch smuggling against DeniedTools: ["hoxi_computer:type"].
	recNoType := SessionRecord{
		DeniedTools: normalizeDeniedTools([]string{"hoxi_computer:type"}),
	}
	deniedBatches := []struct {
		name string
		tool string
		args map[string]interface{}
	}{
		{"direct batch containing type", "hoxi_computer", map[string]interface{}{
			"action": "batch",
			"steps": []interface{}{
				map[string]interface{}{"action": "click", "x": 10, "y": 20},
				map[string]interface{}{"action": "type", "text": "secret"},
			},
		}},
		{"batch with uppercase ACTION and STEPS", "hoxi_computer", map[string]interface{}{
			"ACTION": "BATCH",
			"STEPS": []interface{}{
				map[string]interface{}{"ACTION": "TYPE", "text": "secret"},
			},
		}},
		{"call_mcp_tool wrapped computer batch containing type", "call_mcp_tool", map[string]interface{}{
			"ServerName": "hoxi-computer",
			"ToolName":   "hoxi_computer",
			"Arguments": map[string]interface{}{
				"action": "batch",
				"steps":  []interface{}{map[string]interface{}{"Action": "type", "text": "pw"}},
			},
		}},
		{"batch with colliding step action keys fails closed", "hoxi_computer", map[string]interface{}{
			"action": "batch",
			"steps":  []interface{}{map[string]interface{}{"action": "click", "Action": "type"}},
		}},
		{"batch with colliding top-level steps keys fails closed", "hoxi_computer", map[string]interface{}{
			"action": "batch",
			"steps":  []interface{}{map[string]interface{}{"action": "click"}},
			"Steps":  []interface{}{map[string]interface{}{"action": "type"}},
		}},
		{"batch with empty steps fails closed", "hoxi_computer", map[string]interface{}{
			"action": "batch",
			"steps":  []interface{}{},
		}},
		{"batch with non-object step fails closed", "hoxi_computer", map[string]interface{}{
			"action": "batch",
			"steps":  []interface{}{"click"},
		}},
		{"batch with nested batch step fails closed", "hoxi_computer", map[string]interface{}{
			"action": "batch",
			"steps":  []interface{}{map[string]interface{}{"action": "batch", "steps": []interface{}{map[string]interface{}{"action": "type"}}}},
		}},
	}
	for _, tc := range deniedBatches {
		if _, denied := sessionDeniedToolReason(recNoType, tc.tool, tc.args); !denied {
			t.Errorf("%s: expected deny, got allow", tc.name)
		}
	}

	// Safe hoxi_computer batch containing only click/scroll remains allowed when only type is denied.
	okBatch := map[string]interface{}{
		"action": "batch",
		"steps": []interface{}{
			map[string]interface{}{"action": "click", "x": 10, "y": 20},
			map[string]interface{}{"action": "scroll", "deltaY": -120},
		},
	}
	if reason, denied := sessionDeniedToolReason(recNoType, "hoxi_computer", okBatch); denied {
		t.Fatalf("expected non-type computer batch to be allowed, got deny: %q", reason)
	}

	// 3. DeniedTools enforces exact MCP tool targets and mcp:publish across call_mcp_tool & mcp_call_tool wrappers.
	recDelegated := SessionRecord{
		DeniedTools: normalizeDeniedTools([]string{"hoxi_apps_discover", "hoxi_app_invoke", "hoxi_app_ask", "mcp:publish"}),
	}
	for _, tc := range []struct {
		name string
		tool string
		args map[string]interface{}
	}{
		{"call_mcp_tool targeting hoxi_app_ask", "call_mcp_tool", map[string]interface{}{"ServerName": "hoxi-app-mesh", "ToolName": "hoxi_app_ask"}},
		{"mcp_call_tool targeting hoxi_app_invoke", "mcp_call_tool", map[string]interface{}{"server": "hoxi-app-mesh", "tool": "hoxi_app_invoke"}},
		{"mcp__ prefixed hoxi_app_ask", "mcp__hoxi-app-mesh__hoxi_app_ask", map[string]interface{}{}},
		{"call_mcp_tool colliding ToolName fails closed", "call_mcp_tool", map[string]interface{}{"ServerName": "hoxi-app-mesh", "ToolName": "safe_read", "toolName": "hoxi_app_ask"}},
		{"call_mcp_tool targeting publish blocked by mcp:publish", "call_mcp_tool", map[string]interface{}{"ServerName": "storeapp", "ToolName": "storeapp_product_publish"}},
	} {
		if _, denied := sessionDeniedToolReason(recDelegated, tc.tool, tc.args); !denied {
			t.Errorf("%s: expected deny, got allow", tc.name)
		}
	}
	if reason, denied := sessionDeniedToolReason(recDelegated, "call_mcp_tool", map[string]interface{}{"ServerName": "storeapp", "ToolName": "storeapp_orders_list"}); denied {
		t.Fatalf("expected non-denied read MCP tool to be allowed, got deny: %q", reason)
	}
}
