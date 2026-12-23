package turnstream

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Claude Code runs subagents through its `Agent` (formerly `Task`) tool. The
// subagent's own messages arrive on the same stream tagged with
// `parent_tool_use_id`; its report is the Agent tool_result (foreground) or a
// `system/task_notification` (background). Inner messages go to the
// subagent's child session instead of the parent's timeline.

type claudeSubagentTask struct {
	callID     string
	partID     string
	agentID    string
	background bool
	done       bool
}

func isClaudeSubagentTool(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	return lower == "agent" || lower == "task"
}

// startClaudeSubagent opens the child session for an Agent tool_use and links
// it from the parent's task part.
func (t *TurnTranslator) startClaudeSubagent(callID, partID string, input map[string]interface{}, now int64) []SSEEvent {
	task := &claudeSubagentTask{callID: callID, partID: partID}
	task.background, _ = input["run_in_background"].(bool)
	t.claudeTasks[callID] = task
	evts := t.openChild(callID, ChildSessionSpec{
		Title:   firstString(input["description"], input["subagent_type"], "subagent"),
		Prompt:  firstString(input["prompt"], input["description"]),
		ModelID: firstString(input["model"]),
		Agent:   firstString(input["subagent_type"]),
	}, now)
	if part := t.partsByID[partID]; part != nil && part.State != nil {
		meta := map[string]interface{}{"runner": string(RuntimeClaudeCode), "lastActivityAt": now}
		if id := t.childSessionID(callID); id != "" {
			meta["sessionId"] = id
		}
		part.State.Metadata = meta
	}
	return evts
}

func (t *TurnTranslator) resolveClaudeSubagentTask(callID, agentID string) *claudeSubagentTask {
	if cid := strings.TrimSpace(callID); cid != "" {
		if task := t.claudeTasks[cid]; task != nil {
			return task
		}
		if orig := t.claudeTaskAlias[cid]; orig != "" {
			if task := t.claudeTasks[orig]; task != nil {
				return task
			}
		}
	}
	if aid := strings.TrimSpace(agentID); aid != "" {
		if orig := t.claudeTaskByAgent[aid]; orig != "" {
			if task := t.claudeTasks[orig]; task != nil {
				return task
			}
		}
	}
	return nil
}

func (t *TurnTranslator) bindClaudeSubagentID(task *claudeSubagentTask, agentID string) {
	aid := strings.TrimSpace(agentID)
	if task == nil || aid == "" {
		return
	}
	if task.agentID == "" {
		task.agentID = aid
	}
	t.claudeTaskByAgent[aid] = task.callID
	t.bindChildExternalID(task.callID, aid)
}

func (t *TurnTranslator) reactivateClaudeSubagent(task *claudeSubagentTask, now int64) []SSEEvent {
	if task == nil {
		return nil
	}
	var evts []SSEEvent
	if !task.done {
		if c := t.children[task.callID]; c != nil && c.closed {
			evts = append(evts, t.reopenChild(task.callID)...)
		}
		return evts
	}
	task.done = false
	evts = append(evts, t.reopenChild(task.callID)...)
	if part := t.partsByID[task.partID]; part != nil && part.State != nil {
		part.State.Status = "running"
		part.State.Error = ""
		start := now
		if part.State.Time != nil && part.State.Time.Start > 0 {
			start = part.State.Time.Start
		}
		part.State.Time = &PartTime{Start: start}
		if part.State.Metadata != nil {
			part.State.Metadata["lastActivityAt"] = now
		}
		evts = append(evts, partUpdated(*part))
	}
	return evts
}

func (t *TurnTranslator) handleClaudeTaskStarted(env *claudeRawEvent, now int64) []SSEEvent {
	task := t.resolveClaudeSubagentTask(env.ToolUseID, env.TaskID)
	if task == nil {
		return nil
	}
	t.bindClaudeSubagentID(task, env.TaskID)
	if env.IsBackgrounded != nil && *env.IsBackgrounded {
		task.background = true
	}
	if task.done {
		return t.reactivateClaudeSubagent(task, now)
	}
	return nil
}

func (t *TurnTranslator) handleClaudeTaskNotification(env *claudeRawEvent, now int64) []SSEEvent {
	task := t.resolveClaudeSubagentTask(env.ToolUseID, env.TaskID)
	if task == nil {
		return nil
	}
	t.bindClaudeSubagentID(task, env.TaskID)
	statusLower := strings.ToLower(strings.TrimSpace(env.Status))
	failed := statusLower == "failed" || statusLower == "error"
	stopped := statusLower == "stopped" || statusLower == "killed" || statusLower == "cancelled" || statusLower == "canceled"
	summary := strings.TrimSpace(env.Summary)
	if !task.done {
		if stopped {
			return t.finishClaudeSubagentStopped(task.callID, summary, now)
		}
		return t.finishClaudeSubagent(task.callID, summary, failed, now)
	}
	evts := t.settleClosedChild(task.callID, failed || stopped, now)
	if part := t.partsByID[task.partID]; part != nil && part.State != nil {
		updated := false
		start := now
		if part.State.Time != nil && part.State.Time.Start > 0 {
			start = part.State.Time.Start
		}
		if failed || stopped {
			part.State.Status = "error"
			if stopped {
				part.State.Error = firstNonEmptyStr(summary, StoppedSubagentError)
			} else {
				part.State.Error = firstNonEmptyStr(summary, "subagent failed")
			}
			part.State.Output = ""
			part.State.Time = &PartTime{Start: start, End: now}
			if stopped {
				if part.State.Metadata == nil {
					part.State.Metadata = map[string]interface{}{}
				}
				part.State.Metadata["killed"] = true
				part.State.Metadata["outcome"] = "cancelled"
			}
			updated = true
		} else if summary != "" {
			part.State.Status = "completed"
			part.State.Error = ""
			part.State.Output = summary
			part.State.Time = &PartTime{Start: start, End: now}
			updated = true
		}
		if updated {
			if part.State.Metadata != nil {
				part.State.Metadata["lastActivityAt"] = now
			}
			evts = append(evts, partUpdated(*part))
		}
	}
	return evts
}

func (t *TurnTranslator) handleClaudeSubagentControlToolUse(callID, rawName string, input map[string]interface{}) {
	lower := strings.ToLower(strings.TrimSpace(rawName))
	switch lower {
	case "sendmessage", "send_message":
		target := strings.TrimSpace(firstString(input["to"], input["agent_id"], input["agentId"], input["recipient"], input["Recipient"]))
		if target == "" {
			return
		}
		if orig := t.claudeTaskByAgent[target]; orig != "" {
			t.claudeTaskAlias[callID] = orig
		}
	case "taskstop", "task_stop":
		target := strings.TrimSpace(firstString(input["task_id"], input["taskId"], input["agent_id"], input["agentId"], input["id"]))
		if target != "" {
			t.claudeStopTargets[callID] = target
		}
	}
}

func (t *TurnTranslator) handleClaudeSubagentControlToolResult(callID string, isError bool, now int64) []SSEEvent {
	target, ok := t.claudeStopTargets[callID]
	if !ok {
		return nil
	}
	delete(t.claudeStopTargets, callID)
	if isError {
		return nil
	}
	task := t.resolveClaudeSubagentTask(target, target)
	if task == nil || task.done {
		return nil
	}
	return t.finishClaudeSubagentStopped(task.callID, "", now)
}

func (t *TurnTranslator) handleClaudeSubagentToolResult(task *claudeSubagentTask, rawText string, rawToolUseResult json.RawMessage, isError bool, now int64) []SSEEvent {
	if task == nil {
		return nil
	}
	if aid := extractClaudeAgentID(rawToolUseResult, rawText); aid != "" {
		t.bindClaudeSubagentID(task, aid)
	}
	report := claudeSubagentReport(rawText)
	if isError {
		if !task.done {
			return t.finishClaudeSubagent(task.callID, report, true, now)
		}
		return nil
	}
	// A successful background launch acknowledges immediately; its report comes
	// later as a task_notification.
	if task.background {
		return nil
	}
	if !task.done {
		return t.finishClaudeSubagent(task.callID, report, false, now)
	}
	if report != "" {
		if part := t.partsByID[task.partID]; part != nil && part.State != nil && strings.TrimSpace(part.State.Output) == "" {
			part.State.Output = report
			return []SSEEvent{partUpdated(*part)}
		}
	}
	return nil
}

func extractClaudeAgentID(rawToolUseResult json.RawMessage, text string) string {
	if len(rawToolUseResult) > 0 {
		var obj map[string]interface{}
		if json.Unmarshal(rawToolUseResult, &obj) == nil && obj != nil {
			if aid := strings.TrimSpace(firstString(obj["agentId"], obj["agent_id"], obj["taskId"], obj["task_id"])); aid != "" {
				return aid
			}
		}
	}
	const prefix = "agentId:"
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(trimmed, prefix); ok {
			fields := strings.Fields(rest)
			if len(fields) > 0 {
				return strings.Trim(fields[0], ".,;:'\"()")
			}
		}
	}
	return ""
}

// finishClaudeSubagentStopped marks a background subagent terminated via
// TaskStop or a stopped/killed notification as cancelled/aborted instead of
// completed.
func (t *TurnTranslator) finishClaudeSubagentStopped(callID, reason string, now int64) []SSEEvent {
	task := t.claudeTasks[callID]
	if task == nil || task.done {
		return nil
	}
	task.done = true
	var evts []SSEEvent
	if part := t.partsByID[task.partID]; part != nil && part.State != nil {
		start := now
		if part.State.Time != nil && part.State.Time.Start > 0 {
			start = part.State.Time.Start
		}
		part.State.Status = "error"
		part.State.Error = firstNonEmptyStr(reason, StoppedSubagentError)
		part.State.Output = ""
		part.State.Time = &PartTime{Start: start, End: now}
		if part.State.Metadata == nil {
			part.State.Metadata = map[string]interface{}{}
		}
		part.State.Metadata["lastActivityAt"] = now
		part.State.Metadata["killed"] = true
		part.State.Metadata["outcome"] = "cancelled"
		evts = append(evts, partUpdated(*part))
	}
	return append(evts, t.closeChild(callID, true, now)...)
}

// finishClaudeSubagent completes the task part with the subagent's report.
func (t *TurnTranslator) finishClaudeSubagent(callID, report string, failed bool, now int64) []SSEEvent {
	task := t.claudeTasks[callID]
	if task == nil || task.done {
		return nil
	}
	task.done = true
	var evts []SSEEvent
	if part := t.partsByID[task.partID]; part != nil && part.State != nil {
		start := now
		if part.State.Time != nil && part.State.Time.Start > 0 {
			start = part.State.Time.Start
		}
		part.State.Status = "completed"
		if report != "" || part.State.Output == "" {
			part.State.Output = report
		}
		if failed {
			part.State.Status = "error"
			part.State.Error = firstNonEmptyStr(report, "subagent failed")
			part.State.Output = ""
		}
		part.State.Time = &PartTime{Start: start, End: now}
		if part.State.Metadata != nil {
			part.State.Metadata["lastActivityAt"] = now
		}
		evts = append(evts, partUpdated(*part))
	}
	return append(evts, t.closeChild(callID, failed, now)...)
}

func (t *TurnTranslator) finishClaudeSubagents(failed bool, now int64) []SSEEvent {
	var evts []SSEEvent
	for callID, task := range t.claudeTasks {
		if !task.done {
			evts = append(evts, t.finishClaudeSubagent(callID, "", failed, now)...)
		}
	}
	return evts
}

// feedClaudeChildLine records a subagent's own message in its child session.
func (t *TurnTranslator) feedClaudeChildLine(env *claudeRawEvent, now int64) []SSEEvent {
	task := t.resolveClaudeSubagentTask(env.ParentToolUseID, env.AgentID)
	childKey := env.ParentToolUseID
	if task != nil {
		childKey = task.callID
		t.bindClaudeSubagentID(task, env.AgentID)
	}
	c := t.children[childKey]
	var evts []SSEEvent
	if task != nil && task.done && env.Message != nil && claudeChildStartsNewActivity(env) {
		evts = append(evts, t.reactivateClaudeSubagent(task, now)...)
	}
	if env.Message != nil && env.Message.Usage != nil {
		msgID := firstNonEmptyStr(env.Message.ID, env.APIMessageID)
		normUsage := env.Message.Usage.normalizeForRuntime(t.runtime)
		if t.noteClaudeMsgUsage("child:"+childKey+":"+msgID, normUsage) {
			evts = append(evts, SSEEvent{Type: "message.updated", Properties: map[string]interface{}{"info": t.MsgInfo}})
		}
		if c != nil && c.noteClaudeUsage(msgID, normUsage) {
			evts = append(evts, SSEEvent{Type: "message.updated", Properties: map[string]interface{}{"info": c.asst}})
		}
	}
	if c == nil || env.Message == nil {
		return evts
	}
	msgID := firstNonEmptyStr(env.Message.ID, env.APIMessageID)
	hadChildParts := false
	for idx, blk := range env.Message.Content {
		switch {
		case env.Type == "assistant" && blk.Type == "thinking":
			added := c.upsertText("reasoning", fmt.Sprintf("%s_reason_0", msgID), blk.Thinking, now, now)
			hadChildParts = hadChildParts || len(added) > 0
			evts = append(evts, added...)
		case env.Type == "assistant" && blk.Type == "text":
			added := c.upsertText("text", fmt.Sprintf("%s_text_0", msgID), blk.Text, now, now)
			hadChildParts = hadChildParts || len(added) > 0
			evts = append(evts, added...)
		case env.Type == "assistant" && blk.Type == "tool_use":
			toolKey := firstNonEmptyStr(blk.ID, fmt.Sprintf("%s_tool_%d", msgID, idx))
			added := c.startTool(toolKey, blk.ID, blk.Name, blk.Input, now)
			hadChildParts = hadChildParts || len(added) > 0
			evts = append(evts, added...)
		case env.Type == "user" && blk.Type == "tool_result":
			added := c.finishTool(blk.ToolUseID, claudeToolResultText(blk.Content), blk.IsError, now)
			hadChildParts = hadChildParts || len(added) > 0
			evts = append(evts, added...)
		}
	}
	if hadChildParts && c.closed {
		evts = append(evts, t.settleClosedChild(childKey, false, now)...)
	}
	if task != nil && len(evts) > 0 {
		if part := t.partsByID[task.partID]; part != nil && part.State != nil && part.State.Metadata != nil {
			part.State.Metadata["lastActivityAt"] = now
			evts = append(evts, partUpdated(*part))
		}
	}
	return evts
}

func claudeChildStartsNewActivity(env *claudeRawEvent) bool {
	if env == nil || env.Message == nil {
		return false
	}
	if env.Type == "assistant" {
		return len(env.Message.Content) > 0
	}
	if env.Type == "user" {
		for _, blk := range env.Message.Content {
			if blk.Type == "text" && strings.TrimSpace(blk.Text) != "" {
				return true
			}
		}
	}
	return false
}

func claudeToolResultText(content interface{}) string {
	switch v := content.(type) {
	case string:
		return v
	case []interface{}:
		var texts []string
		for _, item := range v {
			if m, ok := item.(map[string]interface{}); ok && m["type"] == "text" {
				if s, ok := m["text"].(string); ok {
					texts = append(texts, s)
				}
			}
		}
		if len(texts) > 0 {
			return strings.Join(texts, "\n")
		}
	}
	raw, _ := json.Marshal(content)
	return string(raw)
}

// claudeSubagentReport unwraps the hand-back frame Claude Code puts around a
// subagent's report: an explanatory header, then the report indented by two
// spaces, then resume/usage trailers at column zero.
func claudeSubagentReport(text string) string {
	const marker = "The report follows:\n"
	i := strings.Index(text, marker)
	if i < 0 {
		return strings.TrimSpace(text)
	}
	var lines []string
	for _, line := range strings.Split(text[i+len(marker):], "\n") {
		body, ok := strings.CutPrefix(line, "  ")
		if !ok && line != "" {
			break
		}
		lines = append(lines, body)
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}
