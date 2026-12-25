package runner

// Only the process owner's terminal events must wait for CLI teardown. Child
// idle events release file leases that the still-running parent may need.
func shouldDeferCLIEvent(parentID string, evt SSEEvent) bool {
	terminal := evt.Type == "session.error" || evt.Type == "session.idle" ||
		(evt.Type == "session.status" && isOpenCodeIdleStatus(evt.Properties["status"]))
	if !terminal {
		return false
	}
	sid := eventSessionID(evt)
	return sid == "" || sid == parentID
}

// Bind the live terminal failure to exactly one submitted request. Clone both
// levels so the flag cannot leak into shared transcript pointers or history.
func annotateCLIError(events []SSEEvent, requestID string, safe bool) {
	if requestID == "" {
		return
	}
	for _, evt := range events {
		if evt.Type == "session.status" || evt.Type == "session.idle" {
			evt.Properties["cliRequestId"] = requestID
		}
		if evt.Type != "session.error" {
			continue
		}
		msg, ok := evt.Properties["error"].(*MessageError)
		if !ok || msg == nil || msg.Data == nil {
			continue
		}
		copyMsg, data := *msg, *msg.Data
		data.CLIRequestID = requestID
		switch data.Kind {
		case "regionUnavailable", "modelCatalogUnavailable", "quota", "rateLimit", "server", "network", "model":
			data.CLICanFallback = safe
		}
		copyMsg.Data = &data
		evt.Properties["error"] = &copyMsg
	}
}
