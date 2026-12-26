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
func (s *Service) BroadcastOrchestrationUpdated(planID, parentSessionID, status, finalizeStatus, finalizeTurnStatus string, mergedAt int64) {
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
	if fts := strings.TrimSpace(finalizeTurnStatus); fts != "" {
		props["finalizeTurnStatus"] = fts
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

// BroadcastDelegationUpdated notifies connected SSE clients that a
// cross-workspace delegation link was created or changed state.
func (s *Service) BroadcastDelegationUpdated(delegationID, sourceSessionID, targetSessionID, status string) {
	if s == nil {
		return
	}
	props := map[string]interface{}{
		"delegationID": strings.TrimSpace(delegationID),
		"status":       strings.TrimSpace(status),
	}
	if src := strings.TrimSpace(sourceSessionID); src != "" {
		props["sourceSessionID"] = src
	}
	if tgt := strings.TrimSpace(targetSessionID); tgt != "" {
		props["targetSessionID"] = tgt
	}
	s.broadcast("", SSEEvent{
		Type:       "hoxi.delegation.updated",
		Properties: props,
	})
}

// BroadcastDelegationDeleted notifies connected SSE clients that a
// cross-workspace delegation link was removed.
func (s *Service) BroadcastDelegationDeleted(delegationID, sourceSessionID, targetSessionID string) {
	if s == nil {
		return
	}
	props := map[string]interface{}{
		"delegationID": strings.TrimSpace(delegationID),
		"deleted":      true,
	}
	if src := strings.TrimSpace(sourceSessionID); src != "" {
		props["sourceSessionID"] = src
	}
	if tgt := strings.TrimSpace(targetSessionID); tgt != "" {
		props["targetSessionID"] = tgt
	}
	s.broadcast("", SSEEvent{
		Type:       "hoxi.delegation.updated",
		Properties: props,
	})
}

// SetSessionLifecycleObserver registers a callback invoked after session
// lifecycle transitions (status, idle, error, updated, deleted).
func (s *Service) SetSessionLifecycleObserver(fn func(sessionID, eventType string)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.onSessionLifecycle = fn
	s.mu.Unlock()
}

func (s *Service) notifySessionLifecycle(sessionID, eventType string) {
	if s == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	switch eventType {
	case "session.status", "session.idle", "session.error", "session.updated", "session.deleted":
	default:
		return
	}
	s.mu.Lock()
	fn := s.onSessionLifecycle
	s.mu.Unlock()
	if fn != nil {
		fn(sessionID, eventType)
	}
}
