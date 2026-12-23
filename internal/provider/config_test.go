package provider

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/opencode/ocapi"
)

func assertPrivateConfig(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("%s mode = %o, want 600", path, info.Mode().Perm())
	}
}

func TestConfigCredentialMigrationAndUpstreamReload(t *testing.T) {
	_, workspace := setupIsolatedEnv(t)
	userPath := userHoxiModelsPath()
	workspacePath := filepath.Join(workspace, ".hoxi", "models.json")
	// Real persisted compatibility: workspace values override user values, and
	// older versions duplicated literal keys and custom authentication headers.
	for _, path := range []string{userPath, workspacePath} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(`{"provider":{"custom":{"options":{"apiKey":"old-key","baseURL":"https://example.test/v1","headers":{"Authorization":"Bearer header-key"}},"models":{"m1":{"name":"Model"}}}}}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(workspacePath, []byte(`{"provider":{"custom":{"options":{"apiKey":"workspace-key"}}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := EnsureHoxiModelsConfig(workspace); got != userPath {
		t.Fatalf("upstream config = %q, want %q", got, userPath)
	}
	svc := NewService(0, "password", workspace, nil)
	check := func(wantKey string) {
		t.Helper()
		for _, path := range []string{userPath, workspacePath} {
			assertPrivateConfig(t, path)
		}
		user := readJSONMapFile(userPath)
		mirror := readJSONMapFile(workspacePath)
		opts := user["provider"].(map[string]interface{})["custom"].(map[string]interface{})["options"].(map[string]interface{})
		if opts["apiKey"] != wantKey || opts["headers"] == nil {
			t.Fatalf("upstream credentials not preserved: %+v", opts)
		}
		mirrorOpts := mirror["provider"].(map[string]interface{})["custom"].(map[string]interface{})["options"].(map[string]interface{})
		if _, ok := mirrorOpts["apiKey"]; ok {
			t.Fatal("workspace contains apiKey")
		}
		if _, ok := mirrorOpts["headers"]; ok {
			t.Fatal("workspace contains headers")
		}
		if mirrorOpts["baseURL"] != "https://example.test/v1" {
			t.Fatal("workspace lost non-secret options")
		}
		if got := svc.ResolveStoredProviderKey("custom", ""); got != wantKey {
			t.Fatalf("resolved key = %q, want %q", got, wantKey)
		}
	}
	check("workspace-key")
	// Repeated initialization must not erase credentials omitted from the mirror.
	EnsureHoxiModelsConfig(workspace)
	check("workspace-key")
	doc := svc.LoadHoxiConfigDoc()
	doc["provider"].(map[string]interface{})["custom"].(map[string]interface{})["options"].(map[string]interface{})["apiKey"] = "updated-key"
	reloads := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/global/dispose" || r.Method != http.MethodPost {
			t.Errorf("unexpected upstream request: %s %s", r.Method, r.URL.Path)
		}
		username, password, _ := r.BasicAuth()
		if username != "opencode" || password != "password" {
			t.Error("missing upstream authentication")
		}
		upstream := readJSONMapFile(userPath)
		if !reflect.DeepEqual(upstream, doc) {
			t.Error("upstream config not fully persisted before reload")
		}
		reloads++
	}))
	defer server.Close()
	svc.openCode = ocapi.NewForPort(server.Listener.Addr().(*net.TCPAddr).Port, "password")
	if err := svc.PersistHoxiConfigDoc(doc); err != nil {
		t.Fatal(err)
	}
	svc.openCode = ocapi.NewForPort(0, "")
	if reloads != 1 {
		t.Fatalf("reloads = %d, want 1", reloads)
	}
	check("updated-key")
}

func TestConfigSaveFailureDoesNotStripOnlyCredentialCopy(t *testing.T) {
	_, workspace := setupIsolatedEnv(t)
	svc := NewService(0, "", workspace, nil)
	if err := writeJSONMapFile(svc.workspaceHoxiModelsPath(), map[string]interface{}{"provider": map[string]interface{}{"custom": map[string]interface{}{"options": map[string]interface{}{"apiKey": "only-copy"}}}}); err != nil {
		t.Fatal(err)
	}
	// A directory at the destination makes replacement fail even as root.
	if err := os.MkdirAll(userHoxiModelsPath(), 0o700); err != nil {
		t.Fatal(err)
	}
	before := readJSONMapFile(svc.workspaceHoxiModelsPath())
	if err := svc.PersistHoxiConfigDoc(svc.LoadHoxiConfigDoc()); err == nil {
		t.Fatal("expected user config write failure")
	}
	EnsureHoxiModelsConfig(workspace)
	if after := readJSONMapFile(svc.workspaceHoxiModelsPath()); !reflect.DeepEqual(before, after) {
		t.Fatal("failed user save changed workspace credential copy")
	}
}

func TestConfigSamePathAndNoHomeFallback(t *testing.T) {
	home, _ := setupIsolatedEnv(t)
	svc := NewService(0, "", home, nil)
	doc := map[string]interface{}{"provider": map[string]interface{}{"custom": map[string]interface{}{"options": map[string]interface{}{"apiKey": "retained-key"}}}}
	if err := svc.PersistHoxiConfigDoc(doc); err != nil {
		t.Fatal(err)
	}
	if got := svc.ResolveStoredProviderKey("custom", ""); got != "retained-key" {
		t.Fatalf("same-path save lost key: %q", got)
	}
	path := filepath.Join(t.TempDir(), "models.json")
	if err := persistHoxiModelsFiles("", path, doc); err != nil {
		t.Fatal(err)
	}
	assertPrivateConfig(t, path)
	if !reflect.DeepEqual(readJSONMapFile(path), doc) {
		t.Fatal("no-home fallback lost upstream credentials")
	}
}

func TestPersistHoxiModelsStripsWorkspaceMCPHeadersAndRemoveMCPServersPreservesUserEntries(t *testing.T) {
	_, workspace := setupIsolatedEnv(t)
	userPath := userHoxiModelsPath()
	workspacePath := filepath.Join(workspace, ".hoxi", "models.json")

	svc := NewService(0, "", workspace, nil)
	doc := map[string]interface{}{
		"provider": map[string]interface{}{},
		"mcp": map[string]interface{}{
			"user-ordinary-mcp": map[string]interface{}{
				"type":    "remote",
				"url":     "https://user-mcp.example.com/mcp",
				"enabled": true,
				"headers": map[string]interface{}{"Authorization": "Bearer user_secret_tok"},
			},
			"legacy-work-mcp": map[string]interface{}{
				"type":    "remote",
				"url":     "https://work-app.example.com/api/mcp",
				"enabled": true,
				"headers": map[string]interface{}{"Authorization": "Bearer legacy_work_tok"},
			},
		},
	}
	if err := svc.PersistHoxiConfigDoc(doc); err != nil {
		t.Fatalf("PersistHoxiConfigDoc: %v", err)
	}

	// Workspace mirror must strip mcp.*.headers so secrets never leak into project directories.
	mirror := readJSONMapFile(workspacePath)
	mirrorMCP := mirror["mcp"].(map[string]interface{})
	mirrorUser := mirrorMCP["user-ordinary-mcp"].(map[string]interface{})
	if _, hasHeaders := mirrorUser["headers"]; hasHeaders {
		t.Fatalf("workspace mirror leaked mcp headers: %+v", mirrorUser)
	}
	if mirrorUser["url"] != "https://user-mcp.example.com/mcp" {
		t.Fatalf("workspace mirror lost non-secret mcp url: %+v", mirrorUser)
	}

	// User ~/.hoxi/models.json preserves headers for ordinary user MCPs.
	userDoc := readJSONMapFile(userPath)
	userMCP := userDoc["mcp"].(map[string]interface{})
	if hdrs, _ := userMCP["user-ordinary-mcp"].(map[string]interface{})["headers"].(map[string]interface{}); hdrs["Authorization"] != "Bearer user_secret_tok" {
		t.Fatalf("user models.json lost ordinary user MCP headers: %+v", userMCP)
	}

	// RemoveMCPServers removes ONLY named legacy Work servers while leaving ordinary user MCPs intact.
	removed, err := svc.RemoveMCPServers([]string{"legacy-work-mcp", "nonexistent-mcp"})
	if err != nil {
		t.Fatalf("RemoveMCPServers: %v", err)
	}
	if removed != 1 {
		t.Fatalf("removed = %d, want 1", removed)
	}
	after := readJSONMapFile(userPath)["mcp"].(map[string]interface{})
	if _, exists := after["legacy-work-mcp"]; exists {
		t.Fatalf("expected legacy-work-mcp to be removed: %+v", after)
	}
	if after["user-ordinary-mcp"] == nil {
		t.Fatalf("ordinary user MCP was unexpectedly removed: %+v", after)
	}
}

func TestDeferredReloadWhileBusyDoesNotDisposeUntilIdle(t *testing.T) {
	_, workspace := setupIsolatedEnv(t)
	var disposeCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/global/dispose" && r.Method == http.MethodPost {
			disposeCalls.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`true`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	port := server.Listener.Addr().(*net.TCPAddr).Port
	svc := NewService(port, "password", workspace, nil)
	var busy atomic.Bool
	busy.Store(true)
	svc.SetBusyCheck(func() bool { return busy.Load() })

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	doc := map[string]interface{}{
		"provider": map[string]interface{}{
			"custom": map[string]interface{}{
				"options": map[string]interface{}{"apiKey": "busy-safe-key"},
			},
		},
	}
	if err := svc.PersistHoxiConfigDoc(doc); err != nil {
		t.Fatal(err)
	}
	// Direct POST /global/dispose through the provider route must also defer while busy.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/global/dispose", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /global/dispose status = %d, want 200", rec.Code)
	}
	if !svc.HasPendingReload() {
		t.Fatal("expected pending reload while session is busy")
	}
	if got := disposeCalls.Load(); got != 0 {
		t.Fatalf("dispose calls while busy = %d, want 0", got)
	}
	if got := svc.ResolveStoredProviderKey("custom", ""); got != "busy-safe-key" {
		t.Fatalf("expected persisted key immediately while busy, got %q", got)
	}

	// Mark idle and verify the deferred reload flushes exactly once.
	busy.Store(false)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && (disposeCalls.Load() == 0 || svc.HasPendingReload()) {
		time.Sleep(25 * time.Millisecond)
	}
	if got := disposeCalls.Load(); got != 1 {
		t.Fatalf("dispose calls after idle = %d, want 1", got)
	}
	if svc.HasPendingReload() {
		t.Fatal("expected pending reload flag to clear after flush")
	}
}

func TestNormalizeDocModelVariantsImageAndReasoning(t *testing.T) {
	doc := map[string]interface{}{
		"provider": map[string]interface{}{
			"hoxi": map[string]interface{}{
				"npm": "@ai-sdk/openai-compatible",
				"models": map[string]interface{}{
					"claude-opus-4-6": map[string]interface{}{
						"name":      "claude-opus-4-6",
						"reasoning": false,
						"modalities": map[string]interface{}{
							"input":  []interface{}{"text"},
							"output": []interface{}{"text"},
						},
					},
					"MiniMax-M2.7": map[string]interface{}{
						"name": "MiniMax-M2.7",
					},
					"explicit-no-image": map[string]interface{}{
						"name":       "claude-sonnet-4-6",
						"attachment": false,
						"reasoning":  false,
						"modalities": map[string]interface{}{
							"input":  []interface{}{"text"},
							"output": []interface{}{"text"},
						},
					},
				},
			},
			"openai": map[string]interface{}{
				"npm": "@ai-sdk/openai",
				"models": map[string]interface{}{
					"gpt-5-codex": map[string]interface{}{
						"name":       "gpt-5-codex (Codex)",
						"attachment": true,
						"reasoning":  true,
					},
				},
			},
		},
	}

	normalizeDocModelVariants(doc)

	hoxiModels := doc["provider"].(map[string]interface{})["hoxi"].(map[string]interface{})["models"].(map[string]interface{})
	opus := hoxiModels["claude-opus-4-6"].(map[string]interface{})
	if opus["attachment"] != true || !hasImageInputModality(opus) {
		t.Fatalf("expected legacy claude-opus-4-6 to gain image input modality, got: %+v", opus)
	}
	if opus["reasoning"] != true || opus["variants"] == nil {
		t.Fatalf("expected legacy claude-opus-4-6 to gain reasoning variants, got: %+v", opus)
	}

	mm := hoxiModels["MiniMax-M2.7"].(map[string]interface{})
	if mm["attachment"] != true || !hasImageInputModality(mm) || mm["reasoning"] != true {
		t.Fatalf("expected MiniMax-M2.7 to gain image & reasoning capabilities, got: %+v", mm)
	}

	noImg := hoxiModels["explicit-no-image"].(map[string]interface{})
	if noImg["attachment"] != false || hasImageInputModality(noImg) || noImg["reasoning"] != false {
		t.Fatalf("expected explicit attachment=false & reasoning=false to be preserved, got: %+v", noImg)
	}

	codex := doc["provider"].(map[string]interface{})["openai"].(map[string]interface{})["models"].(map[string]interface{})["gpt-5-codex"].(map[string]interface{})
	if !hasImageInputModality(codex) {
		t.Fatalf("expected attachment=true model to receive modalities.input=['text','image'], got: %+v", codex)
	}
}

func TestDefaultModelVariantsVersionParsing(t *testing.T) {
	legacyClaude := []string{
		"claude-3-7-sonnet-20250219",
		"claude-opus-4-20250514",
		"claude-opus-4-1-20250805",
		"claude-sonnet-4-5-20250929",
		"claude-haiku-4.5",
	}
	for _, mid := range legacyClaude {
		v := defaultModelVariants("anthropic", "@ai-sdk/anthropic", mid)
		high, _ := v["high"].(map[string]interface{})
		thinking, _ := high["thinking"].(map[string]interface{})
		if thinking["type"] != "enabled" || thinking["budgetTokens"] != 16000 {
			t.Fatalf("expected legacy budgetTokens for %q, got %+v", mid, high)
		}
	}

	modernClaude := []string{
		"claude-opus-4-6",
		"claude-sonnet-4.6",
		"claude-opus-4-7",
		"claude-sonnet-5",
		"claude-fable-6",
		"opus",
		"sonnet",
	}
	for _, mid := range modernClaude {
		v := defaultModelVariants("anthropic", "@ai-sdk/anthropic", mid)
		high, _ := v["high"].(map[string]interface{})
		thinking, _ := high["thinking"].(map[string]interface{})
		if thinking["type"] != "adaptive" || high["effort"] != "high" {
			t.Fatalf("expected modern adaptive+effort for %q, got %+v", mid, high)
		}
	}

	if _, hasXHigh := defaultModelVariants("anthropic", "@ai-sdk/anthropic", "claude-opus-4-6")["xhigh"]; hasXHigh {
		t.Fatal("expected claude-opus-4-6 to omit xhigh variant")
	}
	for _, mid := range []string{"claude-opus-4-7", "claude-sonnet-5", "opus"} {
		v := defaultModelVariants("anthropic", "@ai-sdk/anthropic", mid)
		xhigh, _ := v["xhigh"].(map[string]interface{})
		if xhigh["effort"] != "xhigh" {
			t.Fatalf("expected claude 4.7+ model %q to include xhigh variant, got %+v", mid, v)
		}
	}
	for _, mid := range []string{"gpt-5.1-codex-max", "gpt-5.2", "gpt-5.3-codex", "gpt-5.4", "gpt-5.4-pro"} {
		v := defaultModelVariants("openai", "@ai-sdk/openai", mid)
		xhigh, _ := v["xhigh"].(map[string]interface{})
		if xhigh["reasoningEffort"] != "xhigh" {
			t.Fatalf("expected openai model %q to include xhigh reasoningEffort, got %+v", mid, v)
		}
	}
	for _, mid := range []string{"gpt-5", "gpt-5-codex", "o3", "o4-mini"} {
		v := defaultModelVariants("openai", "@ai-sdk/openai", mid)
		if _, hasXHigh := v["xhigh"]; hasXHigh {
			t.Fatalf("expected openai model %q to cap variants at high (no unsupported xhigh), got %+v", mid, v)
		}
		high, _ := v["high"].(map[string]interface{})
		if high["reasoningEffort"] != "high" {
			t.Fatalf("expected openai model %q to include high reasoningEffort, got %+v", mid, v)
		}
	}
	if v := defaultModelVariants("openai", "@ai-sdk/openai", "gpt-5-pro-2025-10-06"); len(v) != 1 || v["high"] == nil {
		t.Fatalf("expected dated gpt-5-pro snapshot to expose high-only variant, got %+v", v)
	}
	gem3 := defaultModelVariants("google", "@ai-sdk/google", "gemini-4-argon")
	gemMax, _ := gem3["max"].(map[string]interface{})
	gemMaxCfg, _ := gemMax["thinkingConfig"].(map[string]interface{})
	if gemMaxCfg["thinkingLevel"] != "high" {
		t.Fatalf("expected modern gemini max variant to map safely to thinkingLevel=high, got %+v", gemMax)
	}

	if !isLegacyGeminiBudgetModel("gemini-2.5-pro") || !isLegacyGeminiBudgetModel("gemini-1.5-flash") {
		t.Fatal("expected gemini 1.x/2.x to use legacy thinkingBudget")
	}
	if isLegacyGeminiBudgetModel("gemini-3-pro") || isLegacyGeminiBudgetModel("gemini-4-ultra") || isLegacyGeminiBudgetModel("gemini-5-pro") || isLegacyGeminiBudgetModel("route-1/gemini-3-pro") {
		t.Fatal("expected gemini 3.x+ to use modern thinkingLevel")
	}
	if isLegacyClaudeBudgetModel("route-1/claude-opus-4-6") {
		t.Fatal("expected route-1/claude-opus-4-6 to ignore route prefix version")
	}
}

func TestDeepMergeMapStripsNestedNullsOnMissingParent(t *testing.T) {
	dst := map[string]interface{}{}
	deepMergeMap(dst, map[string]interface{}{
		"mcp": map[string]interface{}{
			"stale": nil,
		},
		"agent": map[string]interface{}{
			"build": map[string]interface{}{
				"model": nil,
			},
			"custom": map[string]interface{}{
				"description": "Custom mode",
				"model":       nil,
			},
		},
	})
	if _, hasMCP := dst["mcp"]; hasMCP {
		t.Fatalf("expected all-null nested mcp patch not to create empty/null map, got %+v", dst["mcp"])
	}
	agentMap, _ := dst["agent"].(map[string]interface{})
	if _, hasBuild := agentMap["build"]; hasBuild {
		t.Fatalf("expected all-null agent.build patch not to persist null model, got %+v", agentMap["build"])
	}
	customMap, ok := agentMap["custom"].(map[string]interface{})
	if !ok || customMap["description"] != "Custom mode" {
		t.Fatalf("expected agent.custom to be kept, got %+v", agentMap)
	}
	if _, hasModel := customMap["model"]; hasModel {
		t.Fatalf("expected null model key to be omitted from agent.custom, got %+v", customMap)
	}
}

func TestReadJSONMapFileAcceptsJSONCCommentsAndTrailingCommas(t *testing.T) {
	path := filepath.Join(t.TempDir(), "opencode.json")
	jsonc := `{
  // Line comment with https://example.com
  "model":/*adjacent comment*/"anthropic/claude-sonnet-4-5", /* block comment */
  "provider": {
    "custom": {
      "options": {
        "baseURL": "https://api.example.com/v1", // keep URL slashes inside strings
      },
    },
  },
}`
	if err := os.WriteFile(path, []byte(jsonc), 0o600); err != nil {
		t.Fatal(err)
	}
	got := readJSONMapFile(path)
	if got == nil || got["model"] != "anthropic/claude-sonnet-4-5" {
		t.Fatalf("expected JSONC config to parse, got %+v", got)
	}

	// Unterminated block comments must NOT silently truncate the rest of the JSON file.
	unterminated := filepath.Join(t.TempDir(), "unterminated.json")
	if err := os.WriteFile(unterminated, []byte(`{"model": "ok"} /* unclosed comment {"provider":{"lost":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if bad := readJSONMapFile(unterminated); bad != nil {
		t.Fatalf("expected unterminated block comment to fail closed rather than silently truncate, got %+v", bad)
	}

	// Unreadable existing user models.json (non-ENOENT error) must NOT be clobbered by EnsureHoxiModelsConfig.
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		_, ws := setupIsolatedEnv(t)
		uPath := userHoxiModelsPath()
		if err := os.MkdirAll(filepath.Dir(uPath), 0o700); err != nil {
			t.Fatal(err)
		}
		protectedContent := []byte(`{"provider":{"keep":{"options":{"apiKey":"must-not-be-clobbered"}}}}`)
		if err := os.WriteFile(uPath, protectedContent, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(uPath, 0o600) })

		EnsureHoxiModelsConfig(ws)

		if err := os.Chmod(uPath, 0o600); err != nil {
			t.Fatal(err)
		}
		afterRaw, err := os.ReadFile(uPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(afterRaw) != string(protectedContent) {
			t.Fatalf("EnsureHoxiModelsConfig clobbered unreadable models.json: got %s", string(afterRaw))
		}
	}
}

func TestEmptyRootDirDoesNotWriteCwdWorkspaceConfig(t *testing.T) {
	setupIsolatedEnv(t)
	cwdDir := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(cwdDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	cfgPath := EnsureHoxiModelsConfig("")
	if cfgPath != userHoxiModelsPath() {
		t.Fatalf("EnsureHoxiModelsConfig(\"\") = %q, want %q", cfgPath, userHoxiModelsPath())
	}
	svc := NewService(0, "", "", nil)
	if got := svc.WorkspaceHoxiModelsPath(); got != "" {
		t.Fatalf("WorkspaceHoxiModelsPath with empty rootDir = %q, want empty", got)
	}
	doc := map[string]interface{}{
		"provider": map[string]interface{}{
			"custom": map[string]interface{}{
				"options": map[string]interface{}{"apiKey": "sk-no-workspace"},
			},
		},
	}
	if err := svc.PersistHoxiConfigDoc(doc); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cwdDir, ".hoxi", "models.json")); !os.IsNotExist(err) {
		t.Fatalf("expected no .hoxi/models.json in process cwd when rootDir is empty, got err=%v", err)
	}
	if got := svc.ResolveStoredProviderKey("custom", ""); got != "sk-no-workspace" {
		t.Fatalf("ResolveStoredProviderKey = %q, want sk-no-workspace", got)
	}
}
