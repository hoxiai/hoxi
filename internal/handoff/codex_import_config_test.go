package handoff

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/hoxiai/hoxi/internal/provider"
	"github.com/hoxiai/hoxi/internal/testutil/execstub"
)

func TestLocalCodexImportDefaultsToCLIWithoutCopyingCredentials(t *testing.T) {
	workspaceDir := t.TempDir()
	homeDir := setupSyntheticCLIHome(t, workspaceDir)
	t.Setenv("HOXI_HOME", t.TempDir())
	t.Setenv("HOXI_CODEX_BIN", execstub.Write(t, t.TempDir(), "codex", `
if [ "$1" = "--version" ]; then echo 'codex-cli 0.42.0'; exit 0; fi
exit 1
`))

	if err := os.WriteFile(filepath.Join(homeDir, ".codex", "auth.json"), []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"test-access","refresh_token":"test-refresh"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := NewService(0, "test", workspaceDir, provider.NewService(0, "test", workspaceDir, nil))
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	status := detectCodexCLIStatus()
	if status.ProviderID != "codex" || status.AuthMode != "codex-runner" || !status.Authenticated || !status.Connected || status.DefaultModel != "o3" {
		t.Fatalf("expected a signed-in Codex runner without any Hoxi import, got %+v", status)
	}
	selectCLI := func() LocalCLIImportResponse {
		t.Helper()
		w := httptest.NewRecorder()
		// Even the old UI's overwrite action must not import credentials by default.
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/hoxi/local-cli/import", bytes.NewBufferString(`{"toolID":"codex-cli","overwrite":true}`)))
		var resp LocalCLIImportResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); w.Code != http.StatusOK || err != nil {
			t.Fatalf("Codex selection HTTP %d: %v", w.Code, err)
		}
		return resp
	}
	if resp := selectCLI(); !resp.OK || resp.ProviderID != "codex" || len(resp.Models) == 0 {
		t.Fatalf("expected runner selection, got %+v", resp)
	}

	svc.SetNativeMaterializer(func(_ context.Context, params NativeMaterializeParams) (map[string]interface{}, error) {
		if params.ProviderID != "codex" || params.ModelID != "gpt-5-codex" {
			t.Fatalf("expected handoff to select the original model on the CLI, got %s/%s", params.ProviderID, params.ModelID)
		}
		return map[string]interface{}{"id": "ses_nat_test"}, nil
	})
	imported, err := svc.materializeExternalSession(context.Background(), HandoffImportRequest{Source: ExternalToolCodex, SessionID: "codex-sess-1"})
	if err != nil || !imported.OK || imported.ResolvedProviderID != "codex" {
		t.Fatalf("default Codex handoff failed: %+v, %v", imported, err)
	}

	t.Setenv("HOXI_CODEX_BIN", filepath.Join(homeDir, "missing-codex"))
	if status := detectCodexCLIStatus(); status.Connected {
		t.Fatalf("session history and credentials should not count as a runnable CLI: %+v", status)
	}
	if resp := selectCLI(); resp.OK || resp.ProviderID != "" {
		t.Fatalf("missing CLI must not fall back to Hoxi Direct: %+v", resp)
	}
	if len(svc.loadHoxiProvidersMap()) != 0 || len(readEngineOpenCodeAuthEntry("openai")) != 0 {
		t.Fatal("Codex CLI selection or handoff wrote Hoxi model config or credentials")
	}
}

func TestImportCodexCLIProviderHonorsCustomConfigTOMLBaseURLAndWireAPI(t *testing.T) {
	homeDir := t.TempDir()
	hoxiHome := t.TempDir()
	wsDir := t.TempDir()
	codexDir := filepath.Join(homeDir, ".codex")
	if err := os.MkdirAll(codexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", homeDir)
	t.Setenv("HOXI_HOME", hoxiHome)
	t.Setenv("CODEX_HOME", codexDir)
	t.Setenv("HOXI_CODEX_BIN", filepath.Join(homeDir, "nonexistent-codex"))
	t.Setenv("CUSTOM_CODEX_GW_KEY", "sk-custom-codex-gateway")

	configTOML := `
model = "gpt-6.2-astra"
model_provider = "corp-gw"

[model_providers.corp-gw]
base_url = "https://gw.corp.example/v1"
env_key = "CUSTOM_CODEX_GW_KEY"
wire_api = "chat"
`
	if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte(configTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexDir, "models_cache.json"), []byte(`{"client_version":"0.165.0","models":[{"slug":"gpt-6.2-astra","display_name":"GPT-6.2 Astra"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	provSvc := provider.NewService(0, "", wsDir, nil)
	svc := NewService(0, "", wsDir, provSvc)
	resp := svc.importCodexCLIProvider()
	if !resp.OK {
		t.Fatalf("expected custom config.toml Codex import to succeed, got %+v", resp)
	}

	oaiProv, ok := svc.loadHoxiProvidersMap()["openai"].(map[string]interface{})
	if !ok {
		t.Fatalf("expected openai provider in models.json")
	}
	if gotNPM := asString(oaiProv["npm"]); gotNPM != "@ai-sdk/openai-compatible" {
		t.Fatalf("npm = %q, want @ai-sdk/openai-compatible for wire_api=chat", gotNPM)
	}
	opts, _ := oaiProv["options"].(map[string]interface{})
	if gotURL := asString(opts["baseURL"]); gotURL != "https://gw.corp.example/v1" {
		t.Fatalf("baseURL = %q, want https://gw.corp.example/v1", gotURL)
	}
	if gotKey := asString(opts["apiKey"]); gotKey != "sk-custom-codex-gateway" {
		t.Fatalf("apiKey = %q, want sk-custom-codex-gateway", gotKey)
	}
	if gotVer := asString(opts["codexVersion"]); gotVer != "0.165.0" {
		t.Fatalf("codexVersion = %q, want 0.165.0", gotVer)
	}
	if direct, _ := opts["codexDirect"].(bool); !direct {
		t.Fatalf("expected options.codexDirect=true on imported Codex provider, got %#v", opts["codexDirect"])
	}
}

func TestIsImportedCodexProviderSurvivesDisplayNameRename(t *testing.T) {
	if !isImportedCodexProvider(map[string]interface{}{
		"name":    "My Custom OpenAI Name",
		"options": map[string]interface{}{"codexDirect": true},
	}) {
		t.Fatal("expected provider with options.codexDirect=true to remain recognized after rename")
	}
	if !isImportedCodexProvider(map[string]interface{}{
		"name": "OpenAI Codex (Local)",
	}) {
		t.Fatal("expected legacy OpenAI Codex (Local) display name to remain recognized")
	}
	if isImportedCodexProvider(map[string]interface{}{
		"name":    "My Custom OpenAI Name",
		"options": map[string]interface{}{"baseURL": "https://api.openai.com/v1"},
	}) {
		t.Fatal("plain custom OpenAI provider must not be classified as imported Codex Direct")
	}
}
