package gateway

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/hoxiai/hoxi/internal/provider"
)

func TestConfiguredMCPServersReadsUserAndWorkspaceModelsJSON(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOXI_HOME", home)

	userModels := map[string]any{
		"mcp": map[string]any{
			"demo-mcp": map[string]any{
				"type":    "remote",
				"url":     "https://demo.example.com/api/mcp",
				"enabled": true,
				"headers": map[string]any{
					"Authorization": "Bearer tok_user_123",
				},
			},
		},
	}
	raw, err := json.Marshal(userModels)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "models.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	wsDir := t.TempDir()
	gw := &Gateway{
		rootDir:   wsDir,
		providers: provider.NewService(0, "", wsDir, nil),
	}
	got := gw.ConfiguredMCPServers(wsDir)
	entry, ok := got["demo-mcp"].(map[string]any)
	if !ok {
		t.Fatalf("expected demo-mcp from ConfiguredMCPServers, got %+v", got)
	}
	hdrs, _ := entry["headers"].(map[string]any)
	if hdrs["Authorization"] != "Bearer tok_user_123" {
		t.Fatalf("unexpected Authorization header: %+v", hdrs)
	}
}

func TestMCPEntryHasHeaders(t *testing.T) {
	if mcpEntryHasHeaders(nil) {
		t.Fatal("nil must return false")
	}
	if mcpEntryHasHeaders(map[string]any{"type": "remote", "url": "https://example.com/mcp"}) {
		t.Fatal("entry without headers must return false")
	}
	if mcpEntryHasHeaders(map[string]any{"headers": map[string]string{"Authorization": "   "}}) {
		t.Fatal("blank header value must return false")
	}
	if !mcpEntryHasHeaders(map[string]any{"headers": map[string]string{"Authorization": "Bearer abc"}}) {
		t.Fatal("string map header must return true")
	}
	if !mcpEntryHasHeaders(map[string]any{"headers": map[string]any{"X-Agent-Token": "tok"}}) {
		t.Fatal("any map header must return true")
	}
}
