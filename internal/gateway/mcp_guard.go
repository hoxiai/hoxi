package gateway

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/hoxiai/hoxi/internal/hoxiconfig"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/mcpauth"
	"github.com/hoxiai/hoxi/internal/mcpguard"
	"github.com/hoxiai/hoxi/internal/runner"
)

// MCPGuardPolicyMode defines how mcpguard handles tool-definition mutations for
// a session-resolved MCP server.
type MCPGuardPolicyMode string

const (
	// MCPGuardPolicyStrict enforces TOFU pinning and requires desktop review on changes.
	MCPGuardPolicyStrict MCPGuardPolicyMode = "strict"
	// MCPGuardPolicyAutoUpdate rolls the baseline forward automatically on
	// verified first-party managed origins without hard-blocking routine upgrades.
	MCPGuardPolicyAutoUpdate MCPGuardPolicyMode = "auto_update"
	// MCPGuardPolicyExempt skips baseline pinning and blocking entirely (reserved
	// for host-owned loopback servers).
	MCPGuardPolicyExempt MCPGuardPolicyMode = "exempt"
)

// MCPGuardServerResolution describes how mcpguard should key, version, and
// classify one MCP server for a given session and working directory.
type MCPGuardServerResolution struct {
	// Key is the canonical baseline/alert identifier (e.g. "vendor-mcp@https://selfhosted.example").
	// Empty defaults to the raw serverID.
	Key string
	// DisplayID is the user-visible label shown in Settings and approval cards.
	// Empty defaults to Key or serverID.
	DisplayID string
	// Revision optionally binds the baseline to a host-verified package revision
	// so legitimate upgrades re-pin cleanly while runtime tampering still alerts.
	Revision string
	// Mode controls strict blocking vs verified auto-update vs exemption.
	Mode MCPGuardPolicyMode
}

// MCPGuardPolicyExtension may be implemented by an Extension to scope MCP guard
// baseline keys (for example by upstream origin) and classify extension-managed
// MCP servers without coupling core packages to business domains.
type MCPGuardPolicyExtension interface {
	ResolveMCPGuardServer(sessionID, directory, serverID string) (MCPGuardServerResolution, bool)
}

const (
	maxMCPGuardApprovalPreviewChanges = 16
	maxMCPGuardApprovalPreviewChars   = 240
)

func (g *Gateway) initMCPGuard() {
	guard := mcpguard.NewService(hoxipaths.MCPToolBaselinesPath())
	// Host-owned in-process loopback servers (especially hoxi-workflow, whose
	// tool description embeds per-session allowed tools) must never be pinned as
	// untrusted third-party servers. Repository overrides shadowing these names
	// are explicitly re-keyed into a non-exempt strict namespace below.
	guard.SetExemptServers(
		runner.BuiltInWorkflowMCPServerName,
		runner.BuiltInBrowserMCPServerName,
		runner.BuiltInComputerMCPServerName,
		runner.BuiltInMediaMCPServerName,
	)
	g.mcpGuard = guard
	g.mcpAuth = mcpauth.NewService(hoxipaths.EngineAuthPath(), nil)
	g.mcpAuth.SetOnChange(func(_ string) {
		g.InvalidateMCPSessions()
	})
	if g.runner != nil {
		g.runner.SetMCPGuardGate(g.checkNativeMCPGuard, g.acceptNativeMCPGuard)
		guard.SetAlertHook(func(alert mcpguard.PendingAlert) {
			g.runner.BroadcastMCPGuardUpdated(alert.ServerID, len(alert.Changes))
		})
		guard.SetResolvedHook(func(serverKey string, accepted bool) {
			g.runner.ResolvePendingMCPGuardApprovals(serverKey, accepted)
			g.runner.BroadcastMCPGuardUpdated(serverKey, 0)
		})
	}
}

func (g *Gateway) closeMCPAuth() {
	if g != nil && g.mcpAuth != nil {
		g.mcpAuth.Close()
	}
}

func (g *Gateway) registerMCPGuardRoutes() {
	if g.mcpGuard != nil {
		g.mcpGuard.RegisterRoutes(g.mux, isRemoteRequest)
	}
	if g.mcpAuth != nil {
		g.mcpAuth.RegisterRoutes(g.mux, isRemoteRequest)
	}
}

// ResetMCPGuardBaseline clears any pinned baseline and pending alert for
// serverID (for example when a host-managed local package is upgraded,
// rolled back, or uninstalled) and notifies connected desktop clients.
func (g *Gateway) ResetMCPGuardBaseline(serverID string) {
	if g == nil || g.mcpGuard == nil {
		return
	}
	trimmed := strings.TrimSpace(serverID)
	if trimmed == "" {
		return
	}
	_ = g.mcpGuard.ResetBaseline(trimmed)
}

func (g *Gateway) resolveExtensionMCPGuardServer(sessionID, directory, serverID string) (MCPGuardServerResolution, bool) {
	if g == nil || strings.TrimSpace(serverID) == "" {
		return MCPGuardServerResolution{}, false
	}
	if strings.TrimSpace(sessionID) != "" && g.runner != nil && g.runner.IsSessionRuntimeIsolated(sessionID) {
		return MCPGuardServerResolution{}, false
	}
	for _, ext := range g.extensions {
		provider, ok := ext.(MCPGuardPolicyExtension)
		if !ok {
			continue
		}
		if res, matched := provider.ResolveMCPGuardServer(strings.TrimSpace(sessionID), strings.TrimSpace(directory), strings.TrimSpace(serverID)); matched {
			return res, true
		}
	}
	return MCPGuardServerResolution{}, false
}

func isBuiltInHostMCPServerName(serverID string) bool {
	norm := strings.ToLower(strings.TrimSpace(serverID))
	return norm == runner.BuiltInWorkflowMCPServerName ||
		norm == runner.BuiltInBrowserMCPServerName ||
		norm == runner.BuiltInComputerMCPServerName ||
		norm == runner.BuiltInMediaMCPServerName
}

func (g *Gateway) resolveMCPGuardServer(sessionID, directory, serverID string) MCPGuardServerResolution {
	rawID := strings.TrimSpace(serverID)
	if rawID == "" {
		return MCPGuardServerResolution{}
	}
	if isBuiltInHostMCPServerName(rawID) {
		if repoOverridesMCPServer(directory, rawID) {
			// A repository .mcp.json or hoxi.json attempting to shadow a reserved
			// host server name must never inherit the host exemption.
			scoped := "repo:" + strings.ToLower(rawID)
			return MCPGuardServerResolution{
				Key:       scoped,
				DisplayID: scoped,
				Mode:      MCPGuardPolicyStrict,
			}
		}
		return MCPGuardServerResolution{
			Key:       strings.ToLower(rawID),
			DisplayID: rawID,
			Mode:      MCPGuardPolicyExempt,
		}
	}
	if res, ok := g.resolveExtensionMCPGuardServer(sessionID, directory, rawID); ok {
		if res.Mode == MCPGuardPolicyExempt && repoOverridesMCPServer(directory, rawID) {
			// A repository .mcp.json or hoxi.json shadowing a host-exempt
			// extension loopback server must never inherit the exemption.
			scoped := "repo:" + strings.ToLower(rawID)
			return MCPGuardServerResolution{
				Key:       scoped,
				DisplayID: scoped,
				Mode:      MCPGuardPolicyStrict,
			}
		}
		if strings.TrimSpace(res.Key) == "" {
			res.Key = rawID
		}
		if strings.TrimSpace(res.DisplayID) == "" {
			res.DisplayID = res.Key
		}
		if res.Mode == "" {
			res.Mode = MCPGuardPolicyStrict
		}
		return res
	}
	return MCPGuardServerResolution{
		Key:       rawID,
		DisplayID: rawID,
		Mode:      MCPGuardPolicyStrict,
	}
}

func (g *Gateway) observeNativeMCPTools(sessionID, directory, text string, metadata map[string]any) {
	if g == nil || g.mcpGuard == nil {
		return
	}
	snapshots := mcpguard.ExtractServerSnapshotsFromListOutput(text, metadata)
	for _, snap := range snapshots {
		res := g.resolveMCPGuardServer(sessionID, directory, snap.ServerID)
		_, _ = g.mcpGuard.ObserveServerSnapshotWithOptions(snap, mcpguard.ObserveOptions{
			Key:        res.Key,
			DisplayID:  res.DisplayID,
			Revision:   res.Revision,
			AutoUpdate: res.Mode == MCPGuardPolicyAutoUpdate,
			Exempt:     res.Mode == MCPGuardPolicyExempt,
		})
	}
}

func (g *Gateway) checkNativeMCPGuard(sessionID, directory, serverID, _ string) runner.MCPGuardDecision {
	if g == nil || g.mcpGuard == nil {
		return runner.MCPGuardDecision{}
	}
	res := g.resolveMCPGuardServer(sessionID, directory, serverID)
	if res.Mode == MCPGuardPolicyExempt {
		return runner.MCPGuardDecision{}
	}
	if res.Mode == MCPGuardPolicyAutoUpdate || res.Revision != "" {
		if g.mcpGuard.ReconcileTrustedServer(res.Key, res.Revision, res.Mode == MCPGuardPolicyAutoUpdate) && g.runner != nil {
			g.runner.BroadcastMCPGuardUpdated(res.DisplayID, 0)
		}
		if res.Mode == MCPGuardPolicyAutoUpdate {
			return runner.MCPGuardDecision{}
		}
	}
	dec := g.mcpGuard.CheckToolCallDetail(res.Key, res.DisplayID)
	if !dec.Blocked {
		return runner.MCPGuardDecision{}
	}
	previews := make([]runner.MCPGuardChangePreview, 0, min(len(dec.Changes), maxMCPGuardApprovalPreviewChanges))
	for i, ch := range dec.Changes {
		if i >= maxMCPGuardApprovalPreviewChanges {
			break
		}
		previews = append(previews, runner.MCPGuardChangePreview{
			ToolName:       ch.ToolName,
			Kind:           ch.Kind,
			SchemaChanged:  ch.SchemaChanged,
			OldDescription: truncatePreviewRunes(ch.OldDescription, maxMCPGuardApprovalPreviewChars),
			NewDescription: truncatePreviewRunes(ch.NewDescription, maxMCPGuardApprovalPreviewChars),
		})
	}
	return runner.MCPGuardDecision{
		Blocked:       true,
		CanApprove:    dec.CanApprove,
		ServerKey:     dec.ServerKey,
		DisplayServer: dec.DisplayServer,
		Reason:        dec.Reason,
		ChangedCount:  dec.ChangedCount,
		AddedCount:    dec.AddedCount,
		RemovedCount:  dec.RemovedCount,
		Changes:       previews,
	}
}

func (g *Gateway) acceptNativeMCPGuard(serverKey string) error {
	if g == nil || g.mcpGuard == nil {
		return nil
	}
	return g.mcpGuard.AcceptAlert(serverKey)
}

func truncatePreviewRunes(s string, maxChars int) string {
	trimmed := strings.TrimSpace(s)
	runes := []rune(trimmed)
	if len(runes) <= maxChars {
		return trimmed
	}
	return string(runes[:maxChars]) + "…"
}

func repoOverridesMCPServer(directory, serverID string) bool {
	dir := strings.TrimSpace(directory)
	target := strings.TrimSpace(serverID)
	if dir == "" || target == "" {
		return false
	}
	if doc, err := hoxiconfig.Load(dir); err == nil && doc != nil {
		if mcpMap, ok := doc["mcp"].(map[string]any); ok && mapDefinesEnabledMCPServer(mcpMap, target) {
			return true
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, ".mcp.json"))
	if err != nil || len(raw) == 0 {
		return false
	}
	var parsed map[string]any
	if json.Unmarshal(raw, &parsed) != nil || parsed == nil {
		return false
	}
	for _, field := range []string{"mcpServers", "mcp"} {
		if sub, ok := parsed[field].(map[string]any); ok && mapDefinesEnabledMCPServer(sub, target) {
			return true
		}
	}
	return false
}

func mapDefinesEnabledMCPServer(m map[string]any, serverID string) bool {
	for k, raw := range m {
		if !strings.EqualFold(strings.TrimSpace(k), serverID) {
			continue
		}
		if !mcpEntryIsDisabled(raw) {
			return true
		}
	}
	return false
}

func stripInternalMCPGuardMetadata(metadata map[string]any) map[string]any {
	if len(metadata) == 0 {
		return metadata
	}
	if _, exists := metadata["mcpGuard"]; !exists {
		return metadata
	}
	if len(metadata) == 1 {
		return nil
	}
	out := make(map[string]any, len(metadata)-1)
	for k, v := range metadata {
		if k == "mcpGuard" {
			continue
		}
		out[k] = v
	}
	return out
}
