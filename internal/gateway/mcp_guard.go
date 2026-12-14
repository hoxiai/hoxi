package gateway

import (
	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/mcpauth"
	"github.com/hoxiai/hoxi/internal/mcpguard"
)

func (g *Gateway) initMCPGuard() {
	guard := mcpguard.NewService(hoxipaths.MCPToolBaselinesPath())
	g.mcpGuard = guard
	g.mcpAuth = mcpauth.NewService(hoxipaths.EngineAuthPath(), nil)
	if g.runner != nil {
		g.runner.SetMCPGuardChecker(guard.CheckToolCall)
		guard.SetAlertHook(func(alert mcpguard.PendingAlert) {
			g.runner.BroadcastMCPGuardUpdated(alert.ServerID, len(alert.Changes))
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

func (g *Gateway) observeNativeMCPTools(text string, metadata map[string]any) {
	if g == nil || g.mcpGuard == nil {
		return
	}
	snapshots := mcpguard.ExtractToolSnapshotsFromListOutput(text, metadata)
	for serverID, tools := range snapshots {
		_, _ = g.mcpGuard.ObserveServerTools(serverID, tools)
	}
}
