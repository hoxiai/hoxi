package gateway

import (
	"net/http"
	"testing"
)

func TestMergeSessionMCPServersOverridesGlobalAndHonorsSuppressions(t *testing.T) {
	globalMCP := map[string]any{
		"user-custom-mcp": map[string]any{
			"type":    "remote",
			"url":     "https://user.example.com/mcp",
			"enabled": true,
			"headers": map[string]any{"Authorization": "Bearer user_tok"},
		},
		"app-a-mcp": map[string]any{
			"type":    "remote",
			"url":     "https://stale.example.com/mcp",
			"enabled": true,
			"headers": map[string]any{"Authorization": "Bearer stale_primary_tok"},
		},
		"public-app-mcp": map[string]any{
			"type":    "remote",
			"url":     "https://old-public.example.com/mcp",
			"enabled": true,
			"headers": map[string]any{"Authorization": "Bearer stale_tok"},
		},
		"revoked-app-mcp": map[string]any{
			"type":    "remote",
			"url":     "https://revoked.example.com/mcp",
			"enabled": true,
			"headers": map[string]any{"Authorization": "Bearer revoked_tok"},
		},
	}

	sessionMCP := map[string]any{
		"app-a-mcp": map[string]any{
			"type":    "remote",
			"url":     "http://127.0.0.1:5400/api/hoxi/work/apps/app-a/remote-mcp/app-a-mcp?sessionID=ses_1&storeId=2",
			"enabled": true,
			"headers": map[string]string{"Authorization": "Bearer gw_tok"},
		},
		// Session server with no headers (e.g. authType=none) must STILL override global entry!
		"public-app-mcp": map[string]any{
			"type":    "remote",
			"url":     "https://fresh-public.example.com/mcp",
			"enabled": true,
		},
		// Explicit suppression marker must remove stale global entry so it cannot leak.
		"revoked-app-mcp": map[string]any{
			"enabled": false,
		},
	}

	merged := mergeSessionMCPServers(globalMCP, sessionMCP)

	// Ordinary user MCP preserved intact.
	if merged["user-custom-mcp"] == nil {
		t.Fatalf("expected user-custom-mcp to be preserved: %+v", merged)
	}
	// Session broker URL overrides stale global entry.
	appA, _ := merged["app-a-mcp"].(map[string]any)
	if appA["url"] != "http://127.0.0.1:5400/api/hoxi/work/apps/app-a/remote-mcp/app-a-mcp?sessionID=ses_1&storeId=2" {
		t.Fatalf("expected session app-a-mcp to override global, got %+v", appA)
	}
	// Headerless session server still overrides global entry.
	pub, _ := merged["public-app-mcp"].(map[string]any)
	if pub["url"] != "https://fresh-public.example.com/mcp" || pub["headers"] != nil {
		t.Fatalf("expected headerless session public-app-mcp to override global, got %+v", pub)
	}
	// Suppressed server must be removed from merged map.
	if _, exists := merged["revoked-app-mcp"]; exists {
		t.Fatalf("expected suppressed revoked-app-mcp to be removed, got %+v", merged["revoked-app-mcp"])
	}
}

type stubDerivedExt struct {
	calls [][3]string
}

func (s *stubDerivedExt) HasSessionContext(string) bool { return false }
func (s *stubDerivedExt) ForgetSession(string)          {}
func (s *stubDerivedExt) RegisterRoutes(*http.ServeMux) {}
func (s *stubDerivedExt) Close()                        {}
func (s *stubDerivedExt) OnDerivedSessionCreated(src, child, dir string) {
	s.calls = append(s.calls, [3]string{src, child, dir})
}

func TestNotifyDerivedSessionCreatedPropagatesToExtensions(t *testing.T) {
	g := NewExtensionTestGateway(t.TempDir(), nil, nil)
	ext := &stubDerivedExt{}
	g.AttachExtension(ext)

	g.notifyDerivedSessionCreated("ses_parent", "ses_child", "/tmp/ws")
	if len(ext.calls) != 1 || ext.calls[0] != [3]string{"ses_parent", "ses_child", "/tmp/ws"} {
		t.Fatalf("unexpected derived session calls: %+v", ext.calls)
	}
}
