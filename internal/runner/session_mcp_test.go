package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func sampleWorkLocalMCPServers() map[string]any {
	return map[string]any{
		"work-local-cutark": map[string]any{
			"type":             "remote",
			"url":              "http://127.0.0.1:5400/api/hoxi/work/apps/cutark/mcp?sessionID=ses_agy_1&storeId=default",
			"headers":          map[string]string{"Authorization": "Bearer secret_gw_token_123"},
			"startupTimeoutMs": 120000,
			"enabled":          true,
		},
		"work-local-stdio": map[string]any{
			"type":             "local",
			"command":          []string{"node", "/opt/pkg/stdio.mjs"},
			"environment":      map[string]string{"HOXI_WORK_APP_ID": "demo"},
			"startupTimeoutMs": 30000,
			"enabled":          true,
		},
		"disabled-server": map[string]any{
			"type":    "remote",
			"url":     "http://127.0.0.1:5400/disabled",
			"enabled": false,
		},
		"../invalid name": map[string]any{
			"type":    "remote",
			"url":     "http://127.0.0.1:5400/bad",
			"enabled": true,
		},
	}
}

func TestPrepareSessionMCPForAntigravityAndGeminiAgy(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	svc := NewService(t.TempDir(), nil, nil, "")
	svc.SetSessionMCPResolver(func(sessionID, directory string) map[string]any {
		if sessionID != "ses_agy_1" {
			return nil
		}
		return sampleWorkLocalMCPServers()
	})

	for _, tc := range []struct {
		name          string
		runtime       string
		geminiUsesAgy bool
	}{
		{name: "antigravity", runtime: string(RuntimeAntigravity), geminiUsesAgy: false},
		{name: "gemini-via-agy", runtime: string(RuntimeGeminiCLI), geminiUsesAgy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := SessionRecord{ID: "ses_agy_1", Runtime: tc.runtime, WorktreePath: t.TempDir()}
			mcpArgs, mcpEnv, geminiMap, cleanup := svc.prepareSessionMCPForTurn(rec, "msg_1", tc.geminiUsesAgy)
			if len(geminiMap) != 0 {
				t.Fatalf("expected no gemini settings map for agy, got %v", geminiMap)
			}
			if len(mcpArgs) != 2 || mcpArgs[0] != "--add-dir" {
				t.Fatalf("expected [--add-dir <dir>], got %v", mcpArgs)
			}
			addDir := mcpArgs[1]
			cfgPath := filepath.Join(addDir, ".agents", "mcp_config.json")
			raw, err := os.ReadFile(cfgPath)
			if err != nil {
				t.Fatalf("read agy mcp_config.json: %v", err)
			}
			info, err := os.Stat(cfgPath)
			if err != nil {
				t.Fatalf("stat mcp_config.json: %v", err)
			}
			if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
				t.Fatalf("mcp_config.json mode = %o, want 0600", info.Mode().Perm())
			}
			var doc struct {
				MCPServers map[string]map[string]any `json:"mcpServers"`
			}
			if err := json.Unmarshal(raw, &doc); err != nil {
				t.Fatalf("unmarshal mcp_config.json: %v", err)
			}
			if len(doc.MCPServers) != 2 {
				t.Fatalf("expected 2 valid enabled servers, got %+v", doc.MCPServers)
			}
			cutark := doc.MCPServers["work-local-cutark"]
			if cutark["serverUrl"] != "http://127.0.0.1:5400/api/hoxi/work/apps/cutark/mcp?sessionID=ses_agy_1&storeId=default" {
				t.Fatalf("unexpected serverUrl: %+v", cutark)
			}
			hdrs, _ := cutark["headers"].(map[string]any)
			if hdrs["Authorization"] != "Bearer secret_gw_token_123" {
				t.Fatalf("missing Authorization header: %+v", cutark)
			}
			stdio := doc.MCPServers["work-local-stdio"]
			if stdio["command"] != "node" {
				t.Fatalf("unexpected stdio entry: %+v", stdio)
			}

			// Loopback NO_PROXY must be injected.
			joinedEnv := strings.Join(mcpEnv, "\n")
			if !strings.Contains(joinedEnv, "NO_PROXY=") || !strings.Contains(joinedEnv, "127.0.0.1") {
				t.Fatalf("expected loopback NO_PROXY in env, got %v", mcpEnv)
			}

			// Merged args must place --add-dir before trailing -p= and never leak token into argv.
			baseArgs := BuildAgyArgs("build", "gemini-4-neon-high", "high", "")
			merged := mergeRuntimeMCPArgs(tc.runtime, tc.geminiUsesAgy, baseArgs, mcpArgs)
			if merged[len(merged)-1] != "-p=" {
				t.Fatalf("expected trailing -p=, got %v", merged)
			}
			if strings.Contains(strings.Join(merged, " "), "secret_gw_token_123") {
				t.Fatalf("gateway token must never appear in argv: %v", merged)
			}

			cleanup()
			if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
				t.Fatalf("expected cleanup to remove secret config %s, err=%v", cfgPath, err)
			}
			sharedDir := filepath.Join(addDir, "shared")
			if st, err := os.Stat(sharedDir); err != nil || !st.IsDir() {
				t.Fatalf("expected canonical shared dir %s preserved across turns, err=%v", sharedDir, err)
			}
			cleanupSessionMCPDirs(map[string]bool{rec.ID: true})
			if _, err := os.Stat(addDir); !os.IsNotExist(err) {
				t.Fatalf("expected session deletion cleanup to remove %s, err=%v", addDir, err)
			}
		})
	}
}

func TestAgySessionSandboxCanonicalDedupSharedAccessAndSecretProtection(t *testing.T) {
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	wsDir := t.TempDir()

	// Seed a legacy per-turn duplicate directory that should be swept automatically.
	legacyDir := filepath.Join(hoxiHome, "sandbox", "session-mcp-ses_agy_dedup-msg_old-12345")
	if err := os.MkdirAll(legacyDir, 0o700); err != nil {
		t.Fatal(err)
	}

	svc := NewService(wsDir, nil, nil, "")
	svc.SetSessionMCPResolver(func(sessionID, _ string) map[string]any {
		return sampleWorkLocalMCPServers()
	})
	rec := SessionRecord{ID: "ses_agy_dedup", Runtime: string(RuntimeAntigravity), WorktreePath: wsDir}

	args1, _, _, cleanup1 := svc.prepareSessionMCPForTurn(rec, "msg_1", false)
	if len(args1) != 2 || args1[0] != "--add-dir" {
		t.Fatalf("turn 1 unexpected args: %v", args1)
	}
	// Legacy duplicate dir must be swept.
	if _, err := os.Stat(legacyDir); !os.IsNotExist(err) {
		t.Fatalf("expected legacy duplicate dir %s to be swept", legacyDir)
	}
	sharedFile := filepath.Join(args1[1], "shared", "manifest.json")
	if err := os.WriteFile(sharedFile, []byte(`{"step":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cleanup1()

	// Turn 2 must reuse the EXACT same canonical sandbox directory and preserve shared/.
	args2, _, _, cleanup2 := svc.prepareSessionMCPForTurn(rec, "msg_2", false)
	defer cleanup2()
	if len(args2) != 2 || args2[1] != args1[1] {
		t.Fatalf("expected identical canonical sandbox dir across turns: turn1=%v turn2=%v", args1, args2)
	}
	if raw, err := os.ReadFile(sharedFile); err != nil || string(raw) != `{"step":1}` {
		t.Fatalf("expected shared artifact preserved across turns: raw=%q err=%v", string(raw), err)
	}

	// Hook guards: .agents/mcp_config.json MUST be denied; shared/ MUST be allowed; foreign brain MUST point to shared/.
	secretCfg := filepath.Join(args2[1], ".agents", "mcp_config.json")
	if reason := agyHookSandboxMCPConfigDenyReason(wsDir, map[string]any{"Path": secretCfg}); reason == "" {
		t.Fatalf("expected hook denial for reading %s", secretCfg)
	}
	if !allPathsInSessionSharedSandbox(rec.ID, wsDir, map[string]any{"Path": sharedFile}) {
		t.Fatalf("expected shared/ file %s to be allowed for parent/child access", sharedFile)
	}
	if allPathsInSessionSharedSandbox("ses_other_session", wsDir, map[string]any{"Path": sharedFile}) {
		t.Fatalf("cross-session access to shared/ file must be denied")
	}
	if allPathsInSessionSharedSandbox(rec.ID, wsDir, map[string]any{"Path": filepath.Join(args2[1], "shared", ".env")}) {
		t.Fatalf("secret filename inside shared/ must not be auto-approved")
	}
	foreignBrain := filepath.Join(hoxiHome, ".gemini", "antigravity-cli", "brain", "conv-parent-123", "scratch", "plan.json")
	reason := agyHookForeignBrainReason(rec.ID, wsDir, "conv-child-456", map[string]any{"Path": foreignBrain})
	if !strings.Contains(reason, filepath.Join(args2[1], "shared")) {
		t.Fatalf("expected foreign-brain denial to direct agent to canonical shared/ dir, got: %s", reason)
	}
}

func TestPrepareSessionMCPForClaudeCode(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	svc := NewService(t.TempDir(), nil, nil, "")
	svc.SetSessionMCPResolver(func(sessionID, _ string) map[string]any {
		return sampleWorkLocalMCPServers()
	})
	rec := SessionRecord{ID: "ses_cld_1", Runtime: string(RuntimeClaudeCode), WorktreePath: t.TempDir()}
	mcpArgs, mcpEnv, _, cleanup := svc.prepareSessionMCPForTurn(rec, "msg_1", false)
	defer cleanup()

	if len(mcpArgs) != 2 || mcpArgs[0] != "--mcp-config" {
		t.Fatalf("expected [--mcp-config <path>], got %v", mcpArgs)
	}
	if strings.Contains(strings.Join(mcpArgs, " "), "secret_gw_token_123") {
		t.Fatalf("gateway token must never appear in claude argv: %v", mcpArgs)
	}
	raw, err := os.ReadFile(mcpArgs[1])
	if err != nil {
		t.Fatalf("read claude mcp-config.json: %v", err)
	}
	var doc struct {
		MCPServers map[string]map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal claude mcp-config.json: %v", err)
	}
	cutark := doc.MCPServers["work-local-cutark"]
	if cutark["type"] != "http" || !strings.Contains(cutark["url"].(string), "/api/hoxi/work/apps/cutark/mcp") {
		t.Fatalf("unexpected claude remote entry: %+v", cutark)
	}
	stdio := doc.MCPServers["work-local-stdio"]
	if stdio["type"] != "stdio" || stdio["command"] != "node" {
		t.Fatalf("unexpected claude stdio entry: %+v", stdio)
	}
	if !strings.Contains(strings.Join(mcpEnv, "\n"), "127.0.0.1") {
		t.Fatalf("expected loopback NO_PROXY in env, got %v", mcpEnv)
	}
	cleanup()
	if _, err := os.Stat(filepath.Dir(mcpArgs[1])); !os.IsNotExist(err) {
		t.Fatalf("expected cleanup to remove config dir, err=%v", err)
	}
}

func TestPrepareSessionMCPForCodexNeverLeaksBearerIntoArgv(t *testing.T) {
	svc := NewService(t.TempDir(), nil, nil, "")
	svc.SetSessionMCPResolver(func(sessionID, _ string) map[string]any {
		return map[string]any{
			"work-local-cutark": map[string]any{
				"type": "remote",
				"url":  "http://127.0.0.1:5400/api/hoxi/work/apps/cutark/mcp?sessionID=ses_cdx_1&storeId=default",
				"headers": map[string]string{
					"Authorization": "Bearer secret_codex_tok",
					"X-Custom":      "custom-secret",
				},
				"startupTimeoutMs": 90000,
				"enabled":          true,
			},
		}
	})
	rec := SessionRecord{ID: "ses_cdx_1", Runtime: string(RuntimeCodex), WorktreePath: t.TempDir()}
	mcpArgs, mcpEnv, _, cleanup := svc.prepareSessionMCPForTurn(rec, "msg_1", false)
	defer cleanup()

	joinedArgs := strings.Join(mcpArgs, " ")
	if strings.Contains(joinedArgs, "secret_codex_tok") || strings.Contains(joinedArgs, "custom-secret") {
		t.Fatalf("codex MCP secrets must never appear in argv: %s", joinedArgs)
	}
	if !strings.Contains(joinedArgs, `mcp_servers."work-local-cutark".bearer_token_env_var="HOXI_SESSION_MCP_BEARER_0"`) {
		t.Fatalf("expected bearer_token_env_var override, got: %s", joinedArgs)
	}
	if !strings.Contains(joinedArgs, `mcp_servers."work-local-cutark".env_http_headers."X-Custom"="HOXI_SESSION_MCP_HDR_0_0"`) {
		t.Fatalf("expected env_http_headers override, got: %s", joinedArgs)
	}
	joinedEnv := strings.Join(mcpEnv, "\n")
	if !strings.Contains(joinedEnv, "HOXI_SESSION_MCP_BEARER_0=secret_codex_tok") ||
		!strings.Contains(joinedEnv, "HOXI_SESSION_MCP_HDR_0_0=custom-secret") {
		t.Fatalf("expected secrets in env, got: %s", joinedEnv)
	}

	baseArgs := BuildCodexArgsWithFast("build", "gpt-5.4", "high", "", false)
	merged := mergeRuntimeMCPArgs(string(RuntimeCodex), false, baseArgs, mcpArgs)
	if merged[len(merged)-1] != "-" {
		t.Fatalf("expected trailing '-' stdin arg for codex, got %v", merged)
	}
}

func TestPrepareSessionMCPForGeminiCLIReadOnlyAndBuild(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	svc := NewService(t.TempDir(), nil, nil, "")
	svc.SetSessionMCPResolver(func(sessionID, _ string) map[string]any {
		return sampleWorkLocalMCPServers()
	})
	rec := SessionRecord{ID: "ses_gem_1", Runtime: string(RuntimeGeminiCLI), WorktreePath: t.TempDir()}
	_, _, geminiMap, _ := svc.prepareSessionMCPForTurn(rec, "msg_1", false)
	if len(geminiMap) != 3 {
		t.Fatalf("expected 2 enabled + 1 suppression directive in gemini MCP map, got %+v", geminiMap)
	}
	if suppressed, _ := geminiMap["disabled-server"].(map[string]any); suppressed["enabled"] != false {
		t.Fatalf("expected disabled-server suppression directive in geminiMap, got %+v", geminiMap["disabled-server"])
	}
	env, cleanup := svc.issueGeminiHookWithMCP("plan", rec.ID, "msg_1", geminiMap)
	defer cleanup()

	var homeDir string
	for _, kv := range env {
		if strings.HasPrefix(kv, geminiCLIHomeEnv+"=") {
			homeDir = strings.TrimPrefix(kv, geminiCLIHomeEnv+"=")
		}
	}
	if homeDir == "" {
		t.Fatalf("expected GEMINI_CLI_HOME in read-only mode with session MCP, got %v", env)
	}
	raw, err := os.ReadFile(filepath.Join(homeDir, ".gemini", "settings.json"))
	if err != nil {
		t.Fatalf("read gemini settings.json: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal settings.json: %v", err)
	}
	if _, hasHooks := doc["hooks"]; hasHooks {
		t.Fatalf("read-only mode should not install hooks: %+v", doc)
	}
	mcps, _ := doc["mcpServers"].(map[string]any)
	if len(mcps) != 2 {
		t.Fatalf("expected 2 enabled gemini MCP entries in settings.json after applying suppression, got %+v", mcps)
	}
	if _, hasDisabled := mcps["disabled-server"]; hasDisabled {
		t.Fatalf("disabled-server must be stripped from gemini settings.json, got %+v", mcps)
	}
	cutark, _ := mcps["work-local-cutark"].(map[string]any)
	if cutark["httpUrl"] != "http://127.0.0.1:5400/api/hoxi/work/apps/cutark/mcp?sessionID=ses_agy_1&storeId=default" {
		t.Fatalf("unexpected gemini cutark entry: %+v", cutark)
	}
	cleanup()
	if _, err := os.Stat(homeDir); !os.IsNotExist(err) {
		t.Fatalf("expected cleanup to remove %s, err=%v", homeDir, err)
	}
}

func TestPrepareSessionMCPForOpenCodeCodeBuddyQoderAndSuppressions(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	t.Setenv("OPENCODE_CONFIG_CONTENT", `{"model":"demo/m1","mcp":{"user-mcp":{"type":"remote","url":"https://user.example/mcp","enabled":true},"stale-app-mcp":{"type":"remote","url":"https://stale.example/mcp","enabled":true}}}`)

	svc := NewService(t.TempDir(), nil, nil, "")
	svc.SetSessionMCPResolver(func(sessionID, _ string) map[string]any {
		return map[string]any{
			"broker-remote-mcp": map[string]any{
				"type":    "remote",
				"url":     "http://127.0.0.1:5400/api/hoxi/work/apps/demo/remote-mcp/demo-mcp?sessionID=" + sessionID + "&storeId=2",
				"headers": map[string]string{"Authorization": "Bearer gw_tok_only"},
				"enabled": true,
			},
			"stale-app-mcp": map[string]any{
				"enabled": false,
			},
		}
	})

	// 1. OpenCode CLI merges OPENCODE_CONFIG_CONTENT with enabled broker server + disabled suppression.
	recOC := SessionRecord{ID: "ses_oc_1", Runtime: string(RuntimeOpenCode), WorktreePath: t.TempDir()}
	ocArgs, ocEnv, _, ocCleanup := svc.prepareSessionMCPForTurn(recOC, "msg_1", false)
	defer ocCleanup()
	if len(ocArgs) != 0 {
		t.Fatalf("expected no CLI args for OpenCode MCP env injection, got %v", ocArgs)
	}
	var ocConfigRaw string
	for _, kv := range ocEnv {
		if strings.HasPrefix(kv, "OPENCODE_CONFIG_CONTENT=") {
			ocConfigRaw = strings.TrimPrefix(kv, "OPENCODE_CONFIG_CONTENT=")
		}
	}
	if ocConfigRaw == "" {
		t.Fatalf("expected OPENCODE_CONFIG_CONTENT in OpenCode env, got %v", ocEnv)
	}
	var ocDoc map[string]any
	if err := json.Unmarshal([]byte(ocConfigRaw), &ocDoc); err != nil {
		t.Fatalf("unmarshal OPENCODE_CONFIG_CONTENT: %v", err)
	}
	if ocDoc["model"] != "demo/m1" {
		t.Fatalf("expected existing OPENCODE_CONFIG_CONTENT fields preserved, got %+v", ocDoc)
	}
	ocMCP, _ := ocDoc["mcp"].(map[string]any)
	if ocMCP["user-mcp"] == nil {
		t.Fatalf("expected ordinary user-mcp preserved in OPENCODE_CONFIG_CONTENT: %+v", ocMCP)
	}
	if broker, _ := ocMCP["broker-remote-mcp"].(map[string]any); broker == nil || broker["enabled"] != true {
		t.Fatalf("expected broker-remote-mcp enabled in OPENCODE_CONFIG_CONTENT: %+v", ocMCP)
	}
	if stale, _ := ocMCP["stale-app-mcp"].(map[string]any); stale == nil || stale["enabled"] != false {
		t.Fatalf("expected stale-app-mcp suppressed with enabled=false in OPENCODE_CONFIG_CONTENT: %+v", ocMCP)
	}

	// 2. CodeBuddy and Qoder both emit --mcp-config <0600-path> with zero secrets in argv.
	for _, rt := range []RuntimeType{RuntimeCodeBuddy, RuntimeQoder} {
		rec := SessionRecord{ID: "ses_" + string(rt), Runtime: string(rt), WorktreePath: t.TempDir()}
		args, env, _, cleanup := svc.prepareSessionMCPForTurn(rec, "msg_1", false)
		if len(args) != 2 || args[0] != "--mcp-config" {
			t.Fatalf("%s: expected [--mcp-config <path>], got %v", rt, args)
		}
		if strings.Contains(strings.Join(args, " "), "gw_tok_only") {
			t.Fatalf("%s: token leaked into argv: %v", rt, args)
		}
		if !strings.Contains(strings.Join(env, "\n"), "127.0.0.1") {
			t.Fatalf("%s: expected loopback NO_PROXY in env: %v", rt, env)
		}
		raw, err := os.ReadFile(args[1])
		if err != nil {
			t.Fatalf("%s: read mcp config: %v", rt, err)
		}
		var doc struct {
			MCPServers map[string]map[string]any `json:"mcpServers"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("%s: unmarshal mcp config: %v", rt, err)
		}
		if doc.MCPServers["broker-remote-mcp"]["type"] != "http" || doc.MCPServers["stale-app-mcp"] != nil {
			t.Fatalf("%s: unexpected mcpServers: %+v", rt, doc.MCPServers)
		}
		cleanup()
		if _, err := os.Stat(filepath.Dir(args[1])); !os.IsNotExist(err) {
			t.Fatalf("%s: expected cleanup to remove temp dir", rt)
		}
	}

	// 3. Codex emits enabled=false for suppressed servers.
	recCodex := SessionRecord{ID: "ses_cdx_sup", Runtime: string(RuntimeCodex), WorktreePath: t.TempDir()}
	cdxArgs, _, _, cdxCleanup := svc.prepareSessionMCPForTurn(recCodex, "msg_1", false)
	defer cdxCleanup()
	if !strings.Contains(strings.Join(cdxArgs, " "), `mcp_servers."stale-app-mcp".enabled=false`) {
		t.Fatalf("expected codex suppression flag for stale-app-mcp, got %v", cdxArgs)
	}

	// 4. Gemini CLI session MCP overrides global ~/.gemini/settings.json and removes suppressed entries.
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)
	gemDir := filepath.Join(fakeHome, ".gemini")
	if err := os.MkdirAll(gemDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gemDir, "settings.json"), []byte(`{
		"mcpServers": {
			"broker-remote-mcp": {"httpUrl": "https://stale-global.example/mcp"},
			"stale-app-mcp": {"httpUrl": "https://revoked-global.example/mcp"},
			"user-gem-mcp": {"httpUrl": "https://user-gem.example/mcp"}
		}
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	recGem := SessionRecord{ID: "ses_gem_sup", Runtime: string(RuntimeGeminiCLI), WorktreePath: t.TempDir()}
	_, _, gemMap, _ := svc.prepareSessionMCPForTurn(recGem, "msg_1", false)
	gemSettingsRaw := geminiHookSettingsWithMCP("", false, gemMap)
	var gemDoc struct {
		MCPServers map[string]map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal(gemSettingsRaw, &gemDoc); err != nil {
		t.Fatalf("unmarshal gemini settings: %v", err)
	}
	if gemDoc.MCPServers["user-gem-mcp"]["httpUrl"] != "https://user-gem.example/mcp" {
		t.Fatalf("expected user-gem-mcp preserved, got %+v", gemDoc.MCPServers)
	}
	if !strings.Contains(gemDoc.MCPServers["broker-remote-mcp"]["httpUrl"].(string), "127.0.0.1:5400/api/hoxi/work/apps/demo/remote-mcp/demo-mcp") {
		t.Fatalf("expected session broker-remote-mcp to override global ~/.gemini/settings.json, got %+v", gemDoc.MCPServers["broker-remote-mcp"])
	}
	if _, leaked := gemDoc.MCPServers["stale-app-mcp"]; leaked {
		t.Fatalf("expected suppressed stale-app-mcp to be deleted from Gemini settings, got %+v", gemDoc.MCPServers)
	}
}
