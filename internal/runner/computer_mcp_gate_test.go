package runner

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/testutil/execstub"
)

func TestPrepareSessionMCPMountsBuiltInComputerForExternalCLIsOnly(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	ws := t.TempDir()
	svc := NewService(ws, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	t.Cleanup(svc.CloseAll)

	revoked := 0
	svc.SetComputerMCPProvider(func(rec SessionRecord, mode, messageID string) (map[string]any, func()) {
		return map[string]any{
			"type":             "remote",
			"url":              "http://127.0.0.1:5400/api/hoxi/computer/mcp",
			"headers":          map[string]string{"Authorization": "Bearer cmcp_tok_" + rec.ID},
			"startupTimeoutMs": 300000,
			"enabled":          true,
		}, func() { revoked++ }
	})

	// 1. All 6 external CLIs receive hoxi-computer in build mode.
	for _, tc := range []struct {
		name          string
		runtime       RuntimeType
		geminiUsesAgy bool
		wantArgFlag   string
	}{
		{"antigravity", RuntimeAntigravity, false, "--add-dir"},
		{"gemini-via-agy", RuntimeGeminiCLI, true, "--add-dir"},
		{"claude-code", RuntimeClaudeCode, false, "--mcp-config"},
		{"codebuddy", RuntimeCodeBuddy, false, "--mcp-config"},
		{"qoder", RuntimeQoder, false, "--mcp-config"},
		{"codex", RuntimeCodex, false, "-c"},
		{"gemini-cli", RuntimeGeminiCLI, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := SessionRecord{ID: "ses_" + tc.name, Runtime: string(tc.runtime), Mode: "build", WorktreePath: ws}
			beforeRevoked := revoked
			mcpArgs, mcpEnv, geminiMap, cleanup := svc.prepareSessionMCPForTurnWithMode(rec, "build", "msg_1", tc.geminiUsesAgy)
			if !svc.hasActiveComputerMCP(rec.ID) {
				t.Fatalf("expected activeComputerMCP for %s", tc.name)
			}
			if tc.wantArgFlag != "" {
				if len(mcpArgs) < 2 || mcpArgs[0] != tc.wantArgFlag {
					t.Fatalf("expected %s arg for %s, got %v", tc.wantArgFlag, tc.name, mcpArgs)
				}
			} else if _, ok := geminiMap[BuiltInComputerMCPServerName]; !ok {
				t.Fatalf("expected %s in gemini MCP map, got %+v", BuiltInComputerMCPServerName, geminiMap)
			}
			if !strings.Contains(strings.Join(mcpEnv, "\n"), "127.0.0.1") {
				t.Fatalf("expected loopback NO_PROXY in env for %s, got %v", tc.name, mcpEnv)
			}
			if strings.Contains(strings.Join(mcpArgs, " "), "cmcp_tok_") {
				t.Fatalf("computer MCP bearer token leaked into argv for %s: %v", tc.name, mcpArgs)
			}
			cleanup()
			if svc.hasActiveComputerMCP(rec.ID) {
				t.Fatalf("expected activeComputerMCP cleared after cleanup for %s", tc.name)
			}
			if revoked != beforeRevoked+1 {
				t.Fatalf("expected provider revoke called once, got delta=%d", revoked-beforeRevoked)
			}
		})
	}

	// 2. Native, OpenCode, read-only modes, isolated sessions, and sessions denying
	//    hoxi_computer entirely must NOT mount hoxi-computer MCP.
	svc.SetSessionContextPolicy(SessionContextPolicy{
		IsolateRuntime: func(mode string) bool { return mode == "qa_portal" },
	})
	skipCases := []struct {
		name string
		rec  SessionRecord
		mode string
	}{
		{"native", SessionRecord{ID: "ses_skip_native", Runtime: string(RuntimeNative), WorktreePath: ws}, "build"},
		{"opencode", SessionRecord{ID: "ses_skip_oc", Runtime: string(RuntimeOpenCode), WorktreePath: ws}, "build"},
		{"plan_mode", SessionRecord{ID: "ses_skip_plan", Runtime: string(RuntimeAntigravity), WorktreePath: ws}, "plan"},
		{"ask_mode", SessionRecord{ID: "ses_skip_ask", Runtime: string(RuntimeClaudeCode), WorktreePath: ws}, "ask"},
		{"isolated_mode", SessionRecord{ID: "ses_skip_iso", Runtime: string(RuntimeAntigravity), Mode: "qa_portal", WorktreePath: ws}, "qa_portal"},
		{"denied_all", SessionRecord{ID: "ses_skip_deny", Runtime: string(RuntimeAntigravity), WorktreePath: ws, DeniedTools: []string{"hoxi_computer"}}, "build"},
	}
	for _, tc := range skipCases {
		t.Run("skip_"+tc.name, func(t *testing.T) {
			mcpArgs, _, geminiMap, cleanup := svc.prepareSessionMCPForTurnWithMode(tc.rec, tc.mode, "msg_1", false)
			defer cleanup()
			if len(mcpArgs) != 0 || len(geminiMap) != 0 || svc.hasActiveComputerMCP(tc.rec.ID) {
				t.Fatalf("%s must not mount hoxi-computer MCP: args=%v gem=%v active=%v", tc.name, mcpArgs, geminiMap, svc.hasActiveComputerMCP(tc.rec.ID))
			}
		})
	}

	// 3. hoxi_computer:write denial still mounts MCP for read-only actions while blocking writes/app-switches.
	roRec := SessionRecord{
		ID:           "ses_ro_computer",
		Runtime:      string(RuntimeCodex),
		WorktreePath: ws,
		DeniedTools:  []string{"hoxi_computer:write"},
	}
	if err := svc.store.Put(roRec); err != nil {
		t.Fatal(err)
	}
	entry, revoke := svc.resolveComputerMCPEntry(roRec, "build", "msg_ro")
	defer revoke()
	if len(entry) == 0 || !svc.hasActiveComputerMCP(roRec.ID) {
		t.Fatal("expected hoxi_computer:write session to still mount computer MCP for read-only actions")
	}
	for _, okInput := range []string{
		`{"action":"status"}`,
		`{"action":"apps"}`,
		`{"action":"state"}`,
		`{"action":"screenshot"}`,
		`{"action":"menu"}`,
	} {
		if err := svc.GateComputerMCPAction(t.Context(), roRec.ID, roRec.Runtime, "build", "msg_ro", json.RawMessage(okInput)); err != nil {
			t.Fatalf("read-only %s should be allowed under hoxi_computer:write, got %v", okInput, err)
		}
	}
	for _, badInput := range []string{
		`{"action":"click","elementID":1}`,
		`{"action":"type","text":"hi"}`,
		`{"action":"screenshot","app":"WeChat"}`,
		`{"action":"menu","menuPath":["File","Save"]}`,
	} {
		if err := svc.GateComputerMCPAction(t.Context(), roRec.ID, roRec.Runtime, "build", "msg_ro", json.RawMessage(badInput)); err == nil {
			t.Fatalf("mutating/app-switch %s must be denied under hoxi_computer:write", badInput)
		}
	}
}

func TestCodexComputerMCPRetryResumesWithoutReplaying(t *testing.T) {
	for _, sameTurn := range []bool{true, false} {
		messageID := "msg_current"
		if !sameTurn {
			messageID = "msg_earlier"
		}
		t.Run(messageID, func(t *testing.T) {
			t.Setenv("HOXI_HOME", t.TempDir())
			ws := t.TempDir()
			svc := NewService(ws, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
			defer svc.CloseAll()
			svc.turnRetryDelays = []time.Duration{time.Millisecond}
			rec := SessionRecord{ID: "ses_computer_retry", Runtime: string(RuntimeCodex), ProjectDir: ws, WorktreePath: ws, Mode: "build"}
			if err := svc.store.Put(rec); err != nil {
				t.Fatal(err)
			}
			bin := execstub.Write(t, t.TempDir(), "codex", `
if [ ! -f attempted ]; then
  cat >/dev/null
  : > attempted
  echo '{"type":"thread.started","thread_id":"thread-computer"}'
  while [ ! -f gate-done ]; do sleep 0.01; done
  echo 'request failed: i/o timeout' >&2
  exit 1
fi
echo "$@" > retry-args
cat > retry-input
echo '{"type":"turn.completed"}'
`)
			events, unsub := svc.Subscribe(rec.ID)
			defer unsub()
			user := MessageInfo{ID: "msg_user", SessionID: rec.ID, Role: "user"}
			if err := svc.startTurnProcess(rec, bin, "build", "m", "", "original-prompt", user, nil, nil, "msg_current"); err != nil {
				t.Fatal(err)
			}
			if err := svc.GateComputerMCPAction(t.Context(), rec.ID, rec.Runtime, "build", messageID, json.RawMessage(`{"action":"status"}`)); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(ws, "gate-done"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			waitForEvent(t, events, "session.idle")
			args, err := os.ReadFile(filepath.Join(ws, "retry-args"))
			if err != nil {
				t.Fatal(err)
			}
			input, err := os.ReadFile(filepath.Join(ws, "retry-input"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(args), "resume thread-computer") != sameTurn || strings.Contains(string(input), "original-prompt") == sameTurn {
				t.Fatalf("wrong retry mode for %s: args=%q input=%q", messageID, args, input)
			}
		})
	}
}

func TestAgyPreToolUseComputerMCPGateAndSchemaCache(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOXI_HOME", filepath.Join(home, ".hoxi"))
	ws := t.TempDir()
	svc := NewService(ws, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	t.Cleanup(svc.CloseAll)
	svc.gate.waitLimit = 50 * time.Millisecond
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeSmart})

	rec := SessionRecord{
		ID:           "ses_agy_cmcp",
		Runtime:      string(RuntimeAntigravity),
		ExternalID:   "conv_agy_c1",
		Mode:         "build",
		ProjectDir:   ws,
		WorktreePath: ws,
	}
	if err := svc.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	// Only activate computer MCP (not browser MCP) to ensure schema read works independently.
	svc.gate.activateComputerMCP(rec.ID)
	defer svc.gate.deactivateComputerMCP(rec.ID)

	cred := hookCredential{runtime: string(RuntimeAntigravity), sessionID: rec.ID, messageID: "msg_1"}
	req := httptest.NewRequest("POST", "http://127.0.0.1/api/hoxi/runner/hook/pretool", nil)

	// 1. Reading agy's own hoxi-computer MCP schema file auto-approves; symlink escape does NOT.
	schemaDir := filepath.Join(home, ".gemini", "antigravity-cli", "mcp", BuiltInComputerMCPServerName)
	if err := os.MkdirAll(schemaDir, 0o700); err != nil {
		t.Fatal(err)
	}
	schemaFile := filepath.Join(schemaDir, BuiltInComputerMCPToolName+".json")
	if err := os.WriteFile(schemaFile, []byte(`{"name":"hoxi_computer"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	dec, reason := svc.decideHookCall(req, cred, hookPayload{
		ConversationID: "conv_agy_c1",
		StepIdx:        2,
		ToolCall: struct {
			Name string                 `json:"name"`
			Args map[string]interface{} `json:"args"`
		}{Name: "read_file", Args: map[string]interface{}{"Path": schemaFile}},
	})
	if dec != hookDecisionApprove {
		t.Fatalf("expected agy hoxi-computer schema read_file auto_approve, got %q (%q)", dec, reason)
	}

	secretFile := filepath.Join(home, ".env")
	if err := os.WriteFile(secretFile, []byte("API_KEY=secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(schemaFile)
	if err := os.Symlink(secretFile, schemaFile); err == nil {
		if isReadToolAllowedInAgyOwnMCPCache(ws, "read_file", map[string]interface{}{"Path": schemaFile}) {
			t.Fatal("symlink pointing to .env must never be allowed as agy computer MCP schema cache")
		}
	}

	// 2. Valid call_mcp_tool passes PreToolUse and stashes one-shot ticket consumed by GateComputerMCPAction.
	clickDec, clickReason := svc.decideHookCall(req, cred, hookPayload{
		ConversationID: "conv_agy_c1",
		StepIdx:        3,
		ToolCall: struct {
			Name string                 `json:"name"`
			Args map[string]interface{} `json:"args"`
		}{
			Name: "call_mcp_tool",
			Args: map[string]interface{}{
				"ServerName": BuiltInComputerMCPServerName,
				"ToolName":   BuiltInComputerMCPToolName,
				"Arguments":  map[string]interface{}{"action": "click", "windowID": "w1", "observationID": "obs1", "elementID": 1},
			},
		},
	})
	if clickDec != hookDecisionApprove {
		t.Fatalf("expected valid computer MCP call to pass PreToolUse to /api/hoxi/computer/action, got %q (%q)", clickDec, clickReason)
	}
	if err := svc.GateComputerMCPAction(context.Background(), rec.ID, rec.Runtime, "build", "msg_1",
		json.RawMessage(`{"action":"click","windowID":"w1","observationID":"obs1","elementID":1}`)); err != nil {
		t.Fatalf("expected GateComputerMCPAction to consume one-shot ticket, got %v", err)
	}

	// 3. Malformed / colliding call_mcp_tool arguments fail closed.
	for name, badArgs := range map[string]map[string]interface{}{
		"missing_arguments": {"ServerName": BuiltInComputerMCPServerName, "ToolName": BuiltInComputerMCPToolName},
		"colliding_action": {
			"ServerName": BuiltInComputerMCPServerName,
			"ToolName":   BuiltInComputerMCPToolName,
			"Arguments":  map[string]interface{}{"action": "status", "Action": "click"},
		},
		"colliding_app": {
			"ServerName": BuiltInComputerMCPServerName,
			"ToolName":   BuiltInComputerMCPToolName,
			"Arguments":  map[string]interface{}{"action": "screenshot", "app": "Notes", "App": "WeChat"},
		},
		"dual_colliding_wrapper_keys": {
			"ServerName": "other",
			"serverName": BuiltInComputerMCPServerName,
			"ToolName":   "other",
			"toolName":   BuiltInComputerMCPToolName,
			"Arguments":  map[string]interface{}{"action": "click"},
		},
	} {
		d, _ := svc.decideHookCall(req, cred, hookPayload{
			ConversationID: "conv_agy_c1",
			StepIdx:        4,
			ToolCall: struct {
				Name string                 `json:"name"`
				Args map[string]interface{} `json:"args"`
			}{Name: "call_mcp_tool", Args: badArgs},
		})
		if d != hookDecisionDeny {
			t.Errorf("%s: got %q, want deny", name, d)
		}
	}

	// 4. Session DeniedTools blocks call_mcp_tool targeting hoxi-computer.
	roRec := SessionRecord{DeniedTools: normalizeDeniedTools([]string{"hoxi_computer:write"})}
	if _, denied := sessionDeniedToolReason(roRec, "call_mcp_tool", map[string]interface{}{
		"ServerName": BuiltInComputerMCPServerName,
		"ToolName":   BuiltInComputerMCPToolName,
		"Arguments":  map[string]interface{}{"action": "click"},
	}); !denied {
		t.Fatal("expected hoxi_computer:write to deny agy call_mcp_tool click")
	}
	if _, denied := sessionDeniedToolReason(roRec, "call_mcp_tool", map[string]interface{}{
		"ServerName": BuiltInComputerMCPServerName,
		"ToolName":   BuiltInComputerMCPToolName,
		"Arguments":  map[string]interface{}{"action": "status"},
	}); denied {
		t.Fatal("expected hoxi_computer:write to allow agy call_mcp_tool status")
	}
	if _, denied := sessionDeniedToolReason(roRec, "call_mcp_tool", map[string]interface{}{
		"ServerName": BuiltInComputerMCPServerName,
		"ToolName":   BuiltInComputerMCPToolName,
		"Arguments":  map[string]interface{}{"action": "screenshot", "app": "WeChat"},
	}); !denied {
		t.Fatal("expected hoxi_computer:write to deny app-switch screenshot")
	}

	// 5. Read-only mode denies hoxi_computer in PreToolUse.
	planRec := rec
	planRec.ID = "ses_agy_cmcp_plan"
	planRec.Mode = "plan"
	if err := svc.store.Put(planRec); err != nil {
		t.Fatal(err)
	}
	svc.gate.activateComputerMCP(planRec.ID)
	defer svc.gate.deactivateComputerMCP(planRec.ID)
	planCred := hookCredential{runtime: string(RuntimeAntigravity), sessionID: planRec.ID, messageID: "msg_plan"}
	if d, _ := svc.decideHookCall(req, planCred, hookPayload{
		ConversationID: "conv_agy_c1",
		StepIdx:        5,
		ToolCall: struct {
			Name string                 `json:"name"`
			Args map[string]interface{} `json:"args"`
		}{
			Name: "call_mcp_tool",
			Args: map[string]interface{}{
				"ServerName": BuiltInComputerMCPServerName,
				"ToolName":   BuiltInComputerMCPToolName,
				"Arguments":  map[string]interface{}{"action": "status"},
			},
		},
	}); d != hookDecisionDeny {
		t.Fatalf("plan mode hoxi_computer = %q, want deny", d)
	}
}

func TestClaudeAndGeminiPreToolUseComputerMCP(t *testing.T) {
	ws := t.TempDir()
	svc := NewService(ws, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	t.Cleanup(svc.CloseAll)
	svc.gate.waitLimit = 50 * time.Millisecond
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeSmart})

	req := httptest.NewRequest("POST", "http://127.0.0.1/hook", nil)

	// Claude Code: valid mcp__hoxi-computer__hoxi_computer passes PreToolUse; colliding keys fail closed.
	ccRec := SessionRecord{ID: "ses_cc_cmcp", Runtime: string(RuntimeClaudeCode), Mode: "build", WorktreePath: ws}
	if err := svc.store.Put(ccRec); err != nil {
		t.Fatal(err)
	}
	svc.gate.activateComputerMCP(ccRec.ID)
	defer svc.gate.deactivateComputerMCP(ccRec.ID)
	ccCred := hookCredential{runtime: string(RuntimeClaudeCode), sessionID: ccRec.ID, messageID: "msg_cc"}
	if d, r := svc.decideClaudeHookCall(req, ccCred, claudeHookPayload{
		PermissionMode: "acceptEdits",
		ToolName:       "mcp__hoxi-computer__hoxi_computer",
		ToolUseID:      "tu_1",
		rawInput:       json.RawMessage(`{"action":"apps"}`),
	}); d != "allow" {
		t.Fatalf("claude apps = %q (%q), want allow", d, r)
	}
	if d, _ := svc.decideClaudeHookCall(req, ccCred, claudeHookPayload{
		PermissionMode: "acceptEdits",
		ToolName:       "mcp__hoxi-computer__hoxi_computer",
		ToolUseID:      "tu_2",
		rawInput:       json.RawMessage(`{"action":"apps","Action":"click"}`),
	}); d != "deny" {
		t.Fatalf("claude colliding keys = %q, want deny", d)
	}

	// Gemini CLI: hoxi_computer and mcp_hoxi-computer_hoxi_computer work; colliding keys fail closed.
	gmRec := SessionRecord{ID: "ses_gm_cmcp", Runtime: string(RuntimeGeminiCLI), Mode: "build", WorktreePath: ws}
	if err := svc.store.Put(gmRec); err != nil {
		t.Fatal(err)
	}
	svc.gate.activateComputerMCP(gmRec.ID)
	defer svc.gate.deactivateComputerMCP(gmRec.ID)
	gmCred := hookCredential{runtime: string(RuntimeGeminiCLI), sessionID: gmRec.ID, messageID: "msg_gm"}
	if d, r := svc.decideGeminiHookCall(req, gmCred, geminiHookPayload{
		ToolName:  "mcp_hoxi-computer_hoxi_computer",
		ToolUseID: "gm_1",
		ToolInput: json.RawMessage(`{"action":"status"}`),
	}); d != "allow" {
		t.Fatalf("gemini status = %q (%q), want allow", d, r)
	}
	if d, _ := svc.decideGeminiHookCall(req, gmCred, geminiHookPayload{
		ToolName:  "hoxi_computer",
		ToolUseID: "gm_2",
		ToolInput: json.RawMessage(`{"action":"status","Action":"click"}`),
	}); d != "deny" {
		t.Fatalf("gemini colliding keys = %q, want deny", d)
	}
}
