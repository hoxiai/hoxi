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

func TestPrepareSessionMCPMountsBuiltInBrowserForExternalCLIsOnly(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	ws := t.TempDir()
	svc := NewService(ws, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	t.Cleanup(svc.CloseAll)

	revoked := 0
	svc.SetBrowserMCPProvider(func(rec SessionRecord, mode, messageID string) (map[string]any, func()) {
		return map[string]any{
			"type":             "remote",
			"url":              "http://127.0.0.1:5400/api/hoxi/browser/mcp",
			"headers":          map[string]string{"Authorization": "Bearer bmcp_tok_" + rec.ID},
			"startupTimeoutMs": 300000,
			"enabled":          true,
		}, func() { revoked++ }
	})

	// 1. All 6 external CLIs receive hoxi-browser in build mode.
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
			if !svc.hasActiveBrowserMCP(rec.ID) {
				t.Fatalf("expected activeBrowserMCP for %s", tc.name)
			}
			if tc.wantArgFlag != "" {
				if len(mcpArgs) < 2 || mcpArgs[0] != tc.wantArgFlag {
					t.Fatalf("expected %s arg for %s, got %v", tc.wantArgFlag, tc.name, mcpArgs)
				}
			} else if _, ok := geminiMap[BuiltInBrowserMCPServerName]; !ok {
				t.Fatalf("expected %s in gemini MCP map, got %+v", BuiltInBrowserMCPServerName, geminiMap)
			}
			if !strings.Contains(strings.Join(mcpEnv, "\n"), "127.0.0.1") {
				t.Fatalf("expected loopback NO_PROXY in env for %s, got %v", tc.name, mcpEnv)
			}
			if strings.Contains(strings.Join(mcpArgs, " "), "bmcp_tok_") {
				t.Fatalf("browser MCP bearer token leaked into argv for %s: %v", tc.name, mcpArgs)
			}
			cleanup()
			if svc.hasActiveBrowserMCP(rec.ID) {
				t.Fatalf("expected activeBrowserMCP cleared after cleanup for %s", tc.name)
			}
			if revoked != beforeRevoked+1 {
				t.Fatalf("expected provider revoke called once, got delta=%d", revoked-beforeRevoked)
			}
		})
	}

	// 2. Native, OpenCode, read-only modes, isolated sessions, and sessions denying
	//    hoxi_browser entirely must NOT mount hoxi-browser MCP.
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
		{"denied_all", SessionRecord{ID: "ses_skip_deny", Runtime: string(RuntimeAntigravity), WorktreePath: ws, DeniedTools: []string{"hoxi_browser"}}, "build"},
	}
	for _, tc := range skipCases {
		t.Run("skip_"+tc.name, func(t *testing.T) {
			mcpArgs, _, geminiMap, cleanup := svc.prepareSessionMCPForTurnWithMode(tc.rec, tc.mode, "msg_1", false)
			defer cleanup()
			if len(mcpArgs) != 0 || len(geminiMap) != 0 || svc.hasActiveBrowserMCP(tc.rec.ID) {
				t.Fatalf("%s must not mount hoxi-browser MCP: args=%v gem=%v active=%v", tc.name, mcpArgs, geminiMap, svc.hasActiveBrowserMCP(tc.rec.ID))
			}
		})
	}

	// 3. hoxi_browser:write denial still mounts MCP so read-only snapshot remains available.
	roRec := SessionRecord{
		ID:           "ses_ro_browser",
		Runtime:      string(RuntimeAntigravity),
		WorktreePath: ws,
		DeniedTools:  []string{"hoxi_browser:write"},
	}
	mcpArgs, _, _, cleanup := svc.prepareSessionMCPForTurnWithMode(roRec, "build", "msg_1", false)
	defer cleanup()
	if len(mcpArgs) == 0 || !svc.hasActiveBrowserMCP(roRec.ID) {
		t.Fatalf("expected hoxi_browser:write session to still mount browser MCP for read-only actions")
	}

	// A single disabled action must not hide unrelated actions from the CLI.
	rec := SessionRecord{ID: "ses_no_snapshot", Runtime: string(RuntimeCodex), WorktreePath: ws, DeniedTools: []string{"hoxi_browser:snapshot"}}
	if err := svc.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	entry, revoke := svc.resolveBrowserMCPEntry(rec, "build", "msg_snap")
	defer revoke()
	if len(entry) == 0 {
		t.Fatal("snapshot-only denial suppressed the whole MCP server")
	}
	if err := svc.GateBrowserMCPAction(t.Context(), rec.ID, rec.Runtime, "build", "msg_snap", json.RawMessage(`{"action":"snapshot"}`)); err == nil {
		t.Fatal("snapshot must still be denied")
	}
	if err := svc.GateBrowserMCPAction(t.Context(), rec.ID, rec.Runtime, "build", "msg_snap", json.RawMessage(`{"action":"screenshot"}`)); err != nil {
		t.Fatalf("screenshot should remain available: %v", err)
	}
}

func TestCodexBrowserMCPRetryResumesWithoutReplaying(t *testing.T) {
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
			rec := SessionRecord{ID: "ses_browser_retry", Runtime: string(RuntimeCodex), ProjectDir: ws, WorktreePath: ws, Mode: "build"}
			if err := svc.store.Put(rec); err != nil {
				t.Fatal(err)
			}
			// The first process exits after the MCP action, without any stdout tool event.
			bin := execstub.Write(t, t.TempDir(), "codex", `
if [ ! -f attempted ]; then
  cat >/dev/null
  : > attempted
  echo '{"type":"thread.started","thread_id":"thread-browser"}'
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
			if err := svc.GateBrowserMCPAction(t.Context(), rec.ID, rec.Runtime, "build", messageID, json.RawMessage(`{"action":"screenshot"}`)); err != nil {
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
			if strings.Contains(string(args), "resume thread-browser") != sameTurn || strings.Contains(string(input), "original-prompt") == sameTurn {
				t.Fatalf("wrong retry mode for %s: args=%q input=%q", messageID, args, input)
			}
		})
	}
}

func TestAgyPreToolUseBrowserMCPApprovalAndOneShotTicket(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOXI_HOME", filepath.Join(home, ".hoxi"))
	ws := t.TempDir()
	svc := NewService(ws, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	t.Cleanup(svc.CloseAll)
	svc.gate.waitLimit = 2 * time.Second
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeSmart})

	rec := SessionRecord{
		ID:           "ses_agy_bmcp",
		Runtime:      string(RuntimeAntigravity),
		ExternalID:   "conv_agy_1",
		Mode:         "build",
		ProjectDir:   ws,
		WorktreePath: ws,
	}
	if err := svc.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	svc.gate.activateBrowserMCP(rec.ID)
	defer svc.gate.deactivateBrowserMCP(rec.ID)

	cred := hookCredential{runtime: string(RuntimeAntigravity), sessionID: rec.ID, messageID: "msg_1"}
	req := httptest.NewRequest("POST", "http://127.0.0.1/api/hoxi/runner/hook/pretool", nil)

	// 1. Reading agy's own hoxi-browser MCP schema file auto-approves; symlink escape or other MCP file does NOT.
	schemaDir := filepath.Join(home, ".gemini", "antigravity-cli", "mcp", BuiltInBrowserMCPServerName)
	if err := os.MkdirAll(schemaDir, 0o700); err != nil {
		t.Fatal(err)
	}
	schemaFile := filepath.Join(schemaDir, BuiltInBrowserMCPToolName+".json")
	if err := os.WriteFile(schemaFile, []byte(`{"name":"hoxi_browser"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	dec, reason := svc.decideHookCall(req, cred, hookPayload{
		ConversationID: "conv_agy_1",
		StepIdx:        2,
		ToolCall: struct {
			Name string                 `json:"name"`
			Args map[string]interface{} `json:"args"`
		}{Name: "read_file", Args: map[string]interface{}{"Path": schemaFile}},
	})
	if dec != hookDecisionApprove {
		t.Fatalf("expected agy MCP schema read_file auto_approve, got %q (%q)", dec, reason)
	}

	// Symlink at schemaFile pointing to a secret file outside mcp cache must NOT auto-approve.
	secretFile := filepath.Join(home, ".env")
	if err := os.WriteFile(secretFile, []byte("API_KEY=secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(schemaFile)
	if err := os.Symlink(secretFile, schemaFile); err == nil {
		if isReadToolAllowedInAgyOwnMCPCache(ws, "read_file", map[string]interface{}{"Path": schemaFile}) {
			t.Fatal("symlink pointing to .env must never be allowed as agy MCP schema cache")
		}
	}
	if isReadToolAllowedInAgyOwnMCPCache(ws, "read_file", map[string]interface{}{
		"Path": filepath.Join(home, ".gemini", "antigravity-cli", "mcp", "other-server", "tool.json"),
	}) {
		t.Fatal("other MCP server schema files must not be auto-approved")
	}

	// 2. Read-only snapshot via call_mcp_tool auto-approves and stashes one-shot ticket.
	snapDec, snapReason := svc.decideHookCall(req, cred, hookPayload{
		ConversationID: "conv_agy_1",
		StepIdx:        3,
		ToolCall: struct {
			Name string                 `json:"name"`
			Args map[string]interface{} `json:"args"`
		}{
			Name: "call_mcp_tool",
			Args: map[string]interface{}{
				"ServerName": BuiltInBrowserMCPServerName,
				"ToolName":   BuiltInBrowserMCPToolName,
				"Arguments":  map[string]interface{}{"action": "snapshot"},
			},
		},
	})
	if snapDec != hookDecisionApprove {
		t.Fatalf("expected snapshot auto_approve, got %q (%q)", snapDec, snapReason)
	}
	if err := svc.GateBrowserMCPAction(context.Background(), rec.ID, rec.Runtime, "build", "msg_1", json.RawMessage(`{"action":"snapshot"}`)); err != nil {
		t.Fatalf("expected GateBrowserMCPAction snapshot to pass, got %v", err)
	}

	// 3. Mutating click prompts once in PreToolUse, stashes one-shot ticket so
	//    GateBrowserMCPAction does NOT double-prompt, and second reuse prompts again.
	events, unsub := svc.Subscribe(rec.ID)
	defer unsub()
	clickResCh := make(chan string, 1)
	go func() {
		d, _ := svc.decideHookCall(req, cred, hookPayload{
			ConversationID: "conv_agy_1",
			StepIdx:        4,
			ToolCall: struct {
				Name string                 `json:"name"`
				Args map[string]interface{} `json:"args"`
			}{
				Name: "call_mcp_tool",
				Args: map[string]interface{}{
					"ServerName": BuiltInBrowserMCPServerName,
					"ToolName":   BuiltInBrowserMCPToolName,
					"Arguments":  map[string]interface{}{"action": "click", "selector": "@e1"},
				},
			},
		})
		clickResCh <- d
	}()
	asked := waitForEvent(t, events, "permission.asked").Properties
	meta, _ := asked["metadata"].(map[string]interface{})
	if meta["tool"] != "hoxi_browser" || meta["description"] != "click @e1" {
		t.Fatalf("expected hoxi_browser click approval card, got %+v", meta)
	}
	replyTestPermission(t, svc, firstString(asked["id"]), "once", "")
	if got := <-clickResCh; got != hookDecisionApprove {
		t.Fatalf("expected click auto_approve after once reply, got %q", got)
	}

	// Consuming the one-shot ticket must succeed immediately without prompting.
	svc.gate.waitLimit = 40 * time.Millisecond
	if err := svc.GateBrowserMCPAction(context.Background(), rec.ID, rec.Runtime, "build", "msg_1", json.RawMessage(`{"selector":"@e1","action":"click"}`)); err != nil {
		t.Fatalf("expected one-shot ticket to bypass second prompt, got %v", err)
	}
	// Replaying the same mutating click without a new PreToolUse ticket must prompt (and time out).
	if err := svc.GateBrowserMCPAction(context.Background(), rec.ID, rec.Runtime, "build", "msg_1", json.RawMessage(`{"action":"click","selector":"@e1"}`)); err == nil {
		t.Fatal("expected replayed click without fresh ticket to prompt/fail")
	}

	// 4. Upload under trusted mode still requires mandatory one-time approval and rejects always.
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeTrusted})
	svc.gate.waitLimit = 2 * time.Second
	for {
		select {
		case <-events:
		default:
			goto drained
		}
	}
drained:
	uploadCh := make(chan string, 1)
	go func() {
		d, _ := svc.decideHookCall(req, cred, hookPayload{
			ConversationID: "conv_agy_1",
			StepIdx:        5,
			ToolCall: struct {
				Name string                 `json:"name"`
				Args map[string]interface{} `json:"args"`
			}{
				Name: "call_mcp_tool",
				Args: map[string]interface{}{
					"ServerName": BuiltInBrowserMCPServerName,
					"ToolName":   BuiltInBrowserMCPToolName,
					"Arguments":  map[string]interface{}{"action": "upload", "files": []interface{}{"README.md"}},
				},
			},
		})
		uploadCh <- d
	}()
	askedUpload := waitForEvent(t, events, "permission.asked").Properties
	if len(stringList(askedUpload["always"])) != 0 {
		t.Fatalf("upload must not offer always patterns, got %v", askedUpload["always"])
	}
	replyTestPermission(t, svc, firstString(askedUpload["id"]), "always", "")
	if got := <-uploadCh; got != hookDecisionDeny {
		t.Fatalf("expected upload with always reply to be denied, got %q", got)
	}

	// 5. Malformed / colliding call_mcp_tool arguments fail closed.
	for name, badArgs := range map[string]map[string]interface{}{
		"missing_arguments": {"ServerName": BuiltInBrowserMCPServerName, "ToolName": BuiltInBrowserMCPToolName},
		"colliding_action": {
			"ServerName": BuiltInBrowserMCPServerName,
			"ToolName":   BuiltInBrowserMCPToolName,
			"Arguments":  map[string]interface{}{"action": "snapshot", "Action": "upload"},
		},
		"dual_colliding_wrapper_keys": {
			"ServerName": "other",
			"serverName": BuiltInBrowserMCPServerName,
			"ToolName":   "other",
			"toolName":   BuiltInBrowserMCPToolName,
			"Arguments":  map[string]interface{}{"action": "upload"},
		},
	} {
		d, _ := svc.decideHookCall(req, cred, hookPayload{
			ConversationID: "conv_agy_1",
			StepIdx:        6,
			ToolCall: struct {
				Name string                 `json:"name"`
				Args map[string]interface{} `json:"args"`
			}{Name: "call_mcp_tool", Args: badArgs},
		})
		if d != hookDecisionDeny {
			t.Errorf("%s: got %q, want deny", name, d)
		}
	}

	// 6. Session hoxi_browser:write denial blocks call_mcp_tool click but allows snapshot.
	roRec := SessionRecord{DeniedTools: normalizeDeniedTools([]string{"hoxi_browser:write"})}
	if _, denied := sessionDeniedToolReason(roRec, "call_mcp_tool", map[string]interface{}{
		"ServerName": BuiltInBrowserMCPServerName,
		"ToolName":   BuiltInBrowserMCPToolName,
		"Arguments":  map[string]interface{}{"action": "click"},
	}); !denied {
		t.Fatal("expected hoxi_browser:write to deny agy call_mcp_tool click")
	}
	if _, denied := sessionDeniedToolReason(roRec, "call_mcp_tool", map[string]interface{}{
		"ServerName": BuiltInBrowserMCPServerName,
		"ToolName":   BuiltInBrowserMCPToolName,
		"Arguments":  map[string]interface{}{"action": "snapshot"},
	}); denied {
		t.Fatal("expected hoxi_browser:write to allow agy call_mcp_tool snapshot")
	}
}

func TestClaudeAndGeminiPreToolUseBrowserMCP(t *testing.T) {
	ws := t.TempDir()
	svc := NewService(ws, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	t.Cleanup(svc.CloseAll)
	svc.gate.waitLimit = 50 * time.Millisecond
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeSmart})

	req := httptest.NewRequest("POST", "http://127.0.0.1/hook", nil)

	// Claude Code: mcp__hoxi-browser__hoxi_browser snapshot auto-allows; upload denies on timeout.
	ccRec := SessionRecord{ID: "ses_cc_bmcp", Runtime: string(RuntimeClaudeCode), WorktreePath: ws}
	if err := svc.store.Put(ccRec); err != nil {
		t.Fatal(err)
	}
	svc.gate.activateBrowserMCP(ccRec.ID)
	defer svc.gate.deactivateBrowserMCP(ccRec.ID)
	ccCred := hookCredential{runtime: string(RuntimeClaudeCode), sessionID: ccRec.ID, messageID: "msg_cc"}
	if d, r := svc.decideClaudeHookCall(req, ccCred, claudeHookPayload{
		PermissionMode: "acceptEdits",
		ToolName:       "mcp__hoxi-browser__hoxi_browser",
		ToolUseID:      "tu_1",
		rawInput:       json.RawMessage(`{"action":"snapshot"}`),
	}); d != "allow" {
		t.Fatalf("claude snapshot = %q (%q), want allow", d, r)
	}
	if d, _ := svc.decideClaudeHookCall(req, ccCred, claudeHookPayload{
		PermissionMode: "acceptEdits",
		ToolName:       "mcp__hoxi-browser__hoxi_browser",
		ToolUseID:      "tu_2",
		rawInput:       json.RawMessage(`{"action":"upload","files":["README.md"]}`),
	}); d != "deny" {
		t.Fatalf("claude timed-out upload = %q, want deny", d)
	}

	// Gemini CLI: hoxi_browser snapshot auto-allows; click prompts/denies on timeout.
	gmRec := SessionRecord{ID: "ses_gm_bmcp", Runtime: string(RuntimeGeminiCLI), WorktreePath: ws}
	if err := svc.store.Put(gmRec); err != nil {
		t.Fatal(err)
	}
	svc.gate.activateBrowserMCP(gmRec.ID)
	defer svc.gate.deactivateBrowserMCP(gmRec.ID)
	gmCred := hookCredential{runtime: string(RuntimeGeminiCLI), sessionID: gmRec.ID, messageID: "msg_gm"}
	if d, r := svc.decideGeminiHookCall(req, gmCred, geminiHookPayload{
		ToolName:  "hoxi_browser",
		ToolUseID: "gm_1",
		ToolInput: json.RawMessage(`{"action":"snapshot"}`),
	}); d != "allow" {
		t.Fatalf("gemini snapshot = %q (%q), want allow", d, r)
	}
	if d, _ := svc.decideGeminiHookCall(req, gmCred, geminiHookPayload{
		ToolName:  "mcp_hoxi-browser_hoxi_browser",
		ToolUseID: "gm_2",
		ToolInput: json.RawMessage(`{"action":"click","selector":"@e1"}`),
	}); d != "deny" {
		t.Fatalf("gemini timed-out click = %q, want deny", d)
	}
}
