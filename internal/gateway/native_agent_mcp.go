package gateway

import (
	"strings"

	"github.com/hoxiai/hoxi-agent/agent"
)

func mcpEntryHasHeaders(raw any) bool {
	entry, ok := raw.(map[string]any)
	if !ok || len(entry) == 0 {
		return false
	}
	switch h := entry["headers"].(type) {
	case map[string]string:
		for k, v := range h {
			if strings.TrimSpace(k) != "" && strings.TrimSpace(v) != "" {
				return true
			}
		}
	case map[string]any:
		for k, v := range h {
			if strings.TrimSpace(k) != "" {
				if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
					return true
				}
			}
		}
	}
	return false
}

func mcpEntryIsDisabled(raw any) bool {
	if raw == nil {
		return true
	}
	entry, ok := raw.(map[string]any)
	if !ok {
		return false
	}
	if enabled, ok := entry["enabled"].(bool); ok && !enabled {
		return true
	}
	if disabled, ok := entry["disabled"].(bool); ok && disabled {
		return true
	}
	return false
}

// mergeSessionMCPServers layers session-scoped MCP definitions over global
// models.json MCP definitions. Session-scoped definitions always take
// precedence over global entries of the same server name, and disabled/nil
// session entries explicitly suppress any global entry with that name so stale
// global credentials cannot leak into an isolated or unauthorized session.
func mergeSessionMCPServers(globalMCP, sessionMCP map[string]any) map[string]any {
	merged := make(map[string]any, len(globalMCP)+len(sessionMCP))
	for k, v := range globalMCP {
		merged[k] = v
	}
	for k, v := range sessionMCP {
		name := strings.TrimSpace(k)
		if name == "" {
			continue
		}
		if mcpEntryIsDisabled(v) {
			delete(merged, name)
			continue
		}
		merged[name] = v
	}
	return merged
}

// InvalidateMCPSessions clears cached remote MCP transport sessions in the
// native Go engine and schedules an OpenCode daemon config reload when active.
// Host extensions call this after credential updates, revocations, account
// switches, or package uninstalls without coupling core to any business domain.
func (g *Gateway) InvalidateMCPSessions() {
	agent.ResetRemoteMCPSessions()
	if g != nil && g.providers != nil {
		g.providers.ReloadOpenCodeGlobalConfig()
	}
}

// RemoveConfiguredMCPServers removes the named server IDs from ~/.hoxi/models.json
// (and its sanitized workspace mirror) without disturbing any other user-configured
// MCP server entries.
func (g *Gateway) RemoveConfiguredMCPServers(serverIDs []string) (int, error) {
	if g == nil || g.providers == nil || len(serverIDs) == 0 {
		return 0, nil
	}
	return g.providers.RemoveMCPServers(serverIDs)
}

func (g *Gateway) notifyDerivedSessionCreated(sourceSessionID, childSessionID, directory string) {
	if g == nil || strings.TrimSpace(childSessionID) == "" {
		return
	}
	for _, ext := range g.extensions {
		if listener, ok := ext.(DerivedSessionExtension); ok {
			listener.OnDerivedSessionCreated(strings.TrimSpace(sourceSessionID), strings.TrimSpace(childSessionID), strings.TrimSpace(directory))
		}
	}
}
