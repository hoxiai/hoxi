package runner

import "strings"

// BroadcastScheduleUpdated notifies connected SSE clients that scheduled task state changed.
func (s *Service) BroadcastScheduleUpdated(scheduleID string) {
	if s == nil {
		return
	}
	s.broadcast("", SSEEvent{
		Type: "hoxi.schedule.updated",
		Properties: map[string]interface{}{
			"scheduleID": strings.TrimSpace(scheduleID),
		},
	})
}

// BroadcastOrchestrationUpdated notifies connected SSE clients that a convoy plan changed.
func (s *Service) BroadcastOrchestrationUpdated(planID, parentSessionID, status, finalizeStatus string, mergedAt int64) {
	if s == nil {
		return
	}
	props := map[string]interface{}{
		"planID": strings.TrimSpace(planID),
		"status": strings.TrimSpace(status),
	}
	if sid := strings.TrimSpace(parentSessionID); sid != "" {
		props["parentSessionID"] = sid
	}
	if fs := strings.TrimSpace(finalizeStatus); fs != "" {
		props["finalizeStatus"] = fs
	}
	if mergedAt > 0 {
		props["mergedAt"] = mergedAt
	}
	s.broadcast("", SSEEvent{
		Type:       "hoxi.orchestration.updated",
		Properties: props,
	})
}

// BroadcastIntakeUpdated notifies connected SSE clients that collaborative intake task state changed.
func (s *Service) BroadcastIntakeUpdated(directory, taskID string) {
	if s == nil {
		return
	}
	props := map[string]interface{}{}
	if dir := strings.TrimSpace(directory); dir != "" {
		props["directory"] = dir
	}
	if id := strings.TrimSpace(taskID); id != "" {
		props["taskID"] = id
	}
	s.broadcast("", SSEEvent{
		Type:       "hoxi.intake.updated",
		Properties: props,
	})
}

// BroadcastCollabUpdated notifies connected SSE clients that extension collaborative task state changed.
func (s *Service) BroadcastCollabUpdated(directory, itemID string) {
	if s == nil {
		return
	}
	props := map[string]interface{}{}
	if dir := strings.TrimSpace(directory); dir != "" {
		props["directory"] = dir
	}
	if id := strings.TrimSpace(itemID); id != "" {
		props["itemID"] = id
	}
	s.broadcast("", SSEEvent{
		Type:       "hoxi.collab.updated",
		Properties: props,
	})
}

// BroadcastMCPGuardUpdated notifies connected SSE clients that an MCP server
// triggered or updated a tool-tampering alert.
func (s *Service) BroadcastMCPGuardUpdated(serverID string, changeCount int) {
	if s == nil {
		return
	}
	s.broadcast("", SSEEvent{
		Type: "hoxi.mcp.guard.updated",
		Properties: map[string]interface{}{
			"serverID":    strings.TrimSpace(serverID),
			"changeCount": changeCount,
		},
	})
}
