package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSessionMCPMountsHoxiMediaAcrossExternalRuntimesAndAgySchemaCache(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOXI_HOME", home)
	t.Setenv("HOME", home)
	ws := t.TempDir()

	svc := NewService(ws, nil, nil, filepath.Join(home, "sessions"))
	t.Cleanup(svc.CloseAll)

	svc.SetMediaMCPProvider(func(rec SessionRecord, mode, messageID string) (map[string]any, func()) {
		return map[string]any{
			"type":    "remote",
			"url":     "http://127.0.0.1:5499/api/hoxi/media/mcp",
			"headers": map[string]string{"Authorization": "Bearer media-test-token"},
			"enabled": true,
		}, func() {}
	})

	cases := []struct {
		name    string
		runtime string
	}{
		{"antigravity", string(RuntimeAntigravity)},
		{"claude", string(RuntimeClaudeCode)},
		{"gemini", string(RuntimeGeminiCLI)},
		{"codex", string(RuntimeCodex)},
		{"opencode", string(RuntimeOpenCode)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := SessionRecord{
				ID:           "ses_media_" + tc.name,
				Runtime:      tc.runtime,
				Mode:         "build",
				WorktreePath: ws,
				ProjectDir:   ws,
			}
			args, env, geminiMap, cleanup := svc.prepareSessionMCPForTurn(rec, "msg_1", false)
			if !svc.hasActiveMediaMCP(rec.ID) {
				t.Fatalf("expected activeMediaMCP for %s", tc.name)
			}
			switch tc.runtime {
			case string(RuntimeGeminiCLI):
				if _, ok := geminiMap[BuiltInMediaMCPServerName]; !ok {
					t.Fatalf("expected %s in gemini MCP map, got %+v", BuiltInMediaMCPServerName, geminiMap)
				}
			case string(RuntimeCodex):
				if !strings.Contains(strings.Join(args, " "), BuiltInMediaMCPServerName) {
					t.Fatalf("expected %s in codex args, got %v", BuiltInMediaMCPServerName, args)
				}
			case string(RuntimeOpenCode):
				if !strings.Contains(strings.Join(env, " "), BuiltInMediaMCPServerName) {
					t.Fatalf("expected %s in opencode env, got %v", BuiltInMediaMCPServerName, env)
				}
			default:
				if len(args) < 2 {
					t.Fatalf("expected MCP config flag for %s, got %v", tc.name, args)
				}
			}
			cleanup()
			if svc.hasActiveMediaMCP(rec.ID) {
				t.Fatalf("expected activeMediaMCP cleared after cleanup for %s", tc.name)
			}
		})
	}

	// Verify AGY own MCP schema cache allows reading hoxi-media tool schemas while rejecting arbitrary files.
	schemaDir := filepath.Join(home, ".gemini", "antigravity-cli", "mcp", BuiltInMediaMCPServerName)
	if err := os.MkdirAll(schemaDir, 0o700); err != nil {
		t.Fatalf("mkdir schemaDir: %v", err)
	}
	imgSchema := filepath.Join(schemaDir, BuiltInMediaImageToolName+".json")
	if err := os.WriteFile(imgSchema, []byte(`{"name":"hoxi_image"}`), 0o600); err != nil {
		t.Fatalf("write schema: %v", err)
	}
	if !isReadToolAllowedInAgyOwnMCPCache(ws, "read_file", map[string]interface{}{"Path": imgSchema}) {
		t.Fatalf("expected AGY MCP schema read allowed for %s", imgSchema)
	}
	secretFile := filepath.Join(schemaDir, ".env")
	_ = os.WriteFile(secretFile, []byte("SECRET=1"), 0o600)
	if isReadToolAllowedInAgyOwnMCPCache(ws, "read_file", map[string]interface{}{"Path": secretFile}) {
		t.Fatal("must reject non-allowlisted file in AGY MCP cache")
	}
}
