package gateway

import (
	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/mcpguard"
)

func (g *Gateway) initMCPGuard() {
	guard := mcpguard.NewService(hoxipaths.MCPToolBaselinesPath())
	g.mcpGuard = guard
	if g.runner != nil {
		g.runner.SetMCPGuardChecker(guard.CheckToolCall)
	}
}

func (g *Gateway) registerMCPGuardRoutes() {
	if g.mcpGuard != nil {
		g.mcpGuard.RegisterRoutes(g.mux, isRemoteRequest)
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
