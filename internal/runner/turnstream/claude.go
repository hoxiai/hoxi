package turnstream

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

type claudeRawEvent struct {
	Type         string                      `json:"type"`
	Subtype      string                      `json:"subtype"`
	SessionID    string                      `json:"session_id"`
	Model        string                      `json:"model"`
	IsError      bool                        `json:"is_error"`
	Result       string                      `json:"result"`
	Error        string                      `json:"error"`
	TotalCostUSD float64                     `json:"total_cost_usd"`
	Usage        *claudeUsage                `json:"usage"`
	ModelUsage   map[string]claudeModelUsage `json:"modelUsage"`
	// Subagent plumbing: inner messages carry parent_tool_use_id / agent_id,
	// system/task_started registers task_id + background state, and
	// system/task_notification reports a subagent's outcome.
	ParentToolUseID string          `json:"parent_tool_use_id"`
	ToolUseID       string          `json:"tool_use_id"`
	TaskID          string          `json:"task_id"`
	AgentID         string          `json:"agent_id"`
	IsBackgrounded  *bool           `json:"is_backgrounded"`
	Status          string          `json:"status"`
	Summary         string          `json:"summary"`
	APIMessageID    string          `json:"api_message_id"`
	ToolUseResult   json.RawMessage `json:"tool_use_result"`
	// system/api_retry: Claude Code is backing off before retrying the API call.
	Attempt      int     `json:"attempt"`
	RetryDelayMs float64 `json:"retry_delay_ms"`
	ErrorStatus  *int    `json:"error_status"`
	Event        *struct {
		Type    string       `json:"type"`
		Index   int          `json:"index"`
		Usage   *claudeUsage `json:"usage"`
		Message *struct {
			ID    string       `json:"id"`
			Model string       `json:"model"`
			Usage *claudeUsage `json:"usage"`
		} `json:"message"`
		Delta *struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Thinking string `json:"thinking"`
		} `json:"delta"`
		ContentBlock *struct {
			Type string `json:"type"`
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"content_block"`
	} `json:"event"`
	Message *struct {
		ID      string       `json:"id"`
		Model   string       `json:"model"`
		Role    string       `json:"role"`
		Usage   *claudeUsage `json:"usage"`
		Content []struct {
			Type      string                 `json:"type"`
			Text      string                 `json:"text"`
			Thinking  string                 `json:"thinking"`
			ID        string                 `json:"id"`
			Name      string                 `json:"name"`
			Input     map[string]interface{} `json:"input"`
			ToolUseID string                 `json:"tool_use_id"`
			Content   interface{}            `json:"content"`
			IsError   bool                   `json:"is_error"`
		} `json:"content"`
	} `json:"message"`
}

func (t *TurnTranslator) advanceClaudeMessage(id string, forceNewStep bool) {
	id = strings.TrimSpace(id)
	if forceNewStep || (id != "" && t.claudeMessageID != "" && id != t.claudeMessageID) {
		t.claudeReasonPartID = ""
		t.claudeTextPartID = ""
		t.stepStartMs = make(map[int]int64)
	}
	if id != "" {
		t.claudeMessageID = id
	}
}

func (t *TurnTranslator) closeActiveClaudeReasoning(now int64) []SSEEvent {
	if t.claudeReasonPartID == "" {
		return nil
	}
	existing, exists := t.partsByID[t.claudeReasonPartID]
	if !exists || existing == nil || existing.Type != "reasoning" {
		return nil
	}
	if existing.Time != nil && existing.Time.End > 0 {
		return nil
	}
	start := t.startedAtMs
	if existing.Time != nil && existing.Time.Start > 0 {
		start = existing.Time.Start
	}
	end := now
	if end < start {
		end = start
	}
	existing.Time = &PartTime{Start: start, End: end}
	return []SSEEvent{{Type: "message.part.updated", Properties: map[string]interface{}{"part": clonePart(*existing)}}}
}

func (t *TurnTranslator) currentClaudeReasonPartID() string {
	if t.claudeReasonPartID == "" {
		t.claudeReasonPartID = fmt.Sprintf("prt_%s_%s_reason_0", t.messageID, t.claudeMessageID)
	}
	return t.claudeReasonPartID
}

func (t *TurnTranslator) currentClaudeTextPartID() string {
	if t.claudeTextPartID == "" {
		t.claudeTextPartID = fmt.Sprintf("prt_%s_%s_text_0", t.messageID, t.claudeMessageID)
	}
	return t.claudeTextPartID
}

func (t *TurnTranslator) feedClaudeLine(line string) []SSEEvent {
	var env claudeRawEvent
	if err := json.Unmarshal([]byte(line), &env); err != nil {
		return nil
	}
	if env.SessionID != "" {
		t.externalID = env.SessionID
	}
	now := time.Now().UnixMilli()
	if env.Type == "system" && env.Subtype == "api_retry" {
		return []SSEEvent{t.claudeRetryStatus(&env, now)}
	}
	evts := t.feedClaudeEvent(&env, now)
	if t.claudeRetrying && env.Type != "system" {
		// Output after a retry means the request went through.
		t.claudeRetrying = false
		busy := SSEEvent{Type: "session.status", Properties: map[string]interface{}{"sessionID": t.sessionID, "status": SessionStatus{Type: "busy"}}}
		evts = append([]SSEEvent{busy}, evts...)
	}
	return evts
}

// claudeRetryStatus surfaces Claude Code's own API backoff (`system/api_retry`)
// as a retry status, so the timeline shows a countdown instead of silence.
func (t *TurnTranslator) claudeRetryStatus(env *claudeRawEvent, now int64) SSEEvent {
	t.claudeRetrying = true
	status := SessionStatus{
		Type:    "retry",
		Attempt: env.Attempt,
		Message: claudeRetryMessage(env.Error, env.ErrorStatus),
		Next:    now + int64(env.RetryDelayMs),
	}
	return SSEEvent{Type: "session.status", Properties: map[string]interface{}{"sessionID": t.sessionID, "status": status}}
}

func claudeRetryMessage(category string, httpStatus *int) string {
	labels := map[string]string{
		"rate_limit":             "Rate limited",
		"overloaded":             "Provider is overloaded",
		"server_error":           "Server error",
		"authentication_failed":  "Authentication failed",
		"cloud_credential_error": "Cloud credentials error",
	}
	msg := labels[category]
	if msg == "" {
		msg = "API request failed"
	}
	if httpStatus != nil && *httpStatus > 0 {
		msg += fmt.Sprintf(" (HTTP %d)", *httpStatus)
	}
	return msg
}

func (t *TurnTranslator) feedClaudeEvent(env *claudeRawEvent, now int64) []SSEEvent {
	if env.ParentToolUseID != "" || (env.AgentID != "" && env.Type != "system") {
		return t.feedClaudeChildLine(env, now)
	}

	switch env.Type {
	case "system":
		if env.Subtype == "task_started" {
			return t.handleClaudeTaskStarted(env, now)
		}
		if env.Subtype == "task_notification" && (env.ToolUseID != "" || env.TaskID != "") {
			return t.handleClaudeTaskNotification(env, now)
		}
		if env.Subtype == "init" && env.Model != "" && t.MsgInfo.ModelID == "" {
			t.MsgInfo.ModelID = env.Model
			return []SSEEvent{{Type: "message.updated", Properties: map[string]interface{}{"info": t.MsgInfo}}}
		}
		return nil

	case "stream_event":
		if env.Event == nil {
			return nil
		}
		var infoUpdated bool
		if env.Event.Type == "message_start" {
			msgID := env.APIMessageID
			if env.Event.Message != nil {
				if env.Event.Message.ID != "" {
					msgID = env.Event.Message.ID
				}
				if env.Event.Message.Model != "" && t.MsgInfo.ModelID == "" {
					t.MsgInfo.ModelID = env.Event.Message.Model
					infoUpdated = true
				}
				if t.noteClaudeMsgUsage(msgID, env.Event.Message.Usage) {
					infoUpdated = true
				}
			}
			t.advanceClaudeMessage(msgID, true)
		} else if env.APIMessageID != "" {
			t.advanceClaudeMessage(env.APIMessageID, false)
		}
		if env.Event.Usage != nil && t.noteClaudeMsgUsage(firstNonEmptyStr(t.claudeMessageID, env.APIMessageID), env.Event.Usage) {
			infoUpdated = true
		}
		withInfo := func(evts []SSEEvent) []SSEEvent {
			if infoUpdated {
				return append(evts, SSEEvent{Type: "message.updated", Properties: map[string]interface{}{"info": t.MsgInfo}})
			}
			return evts
		}
		if env.Event.Type == "content_block_start" && env.Event.ContentBlock != nil &&
			env.Event.ContentBlock.Type != "" && env.Event.ContentBlock.Type != "thinking" {
			return withInfo(t.closeActiveClaudeReasoning(now))
		}
		if env.Event.Delta == nil {
			return withInfo(nil)
		}
		idx := env.Event.Index
		if _, ok := t.stepStartMs[idx]; !ok {
			t.stepStartMs[idx] = now
		}
		startMs := t.stepStartMs[idx]
		switch env.Event.Delta.Type {
		case "thinking_delta":
			delta := env.Event.Delta.Thinking
			if delta == "" {
				return nil
			}
			rID := t.currentClaudeReasonPartID()
			var evts []SSEEvent
			part, exists := t.partsByID[rID]
			if !exists {
				part = &MessagePart{
					ID:        rID,
					SessionID: t.sessionID,
					MessageID: t.messageID,
					Type:      "reasoning",
					Text:      "",
					Time:      &PartTime{Start: startMs},
				}
				t.partsByID[rID] = part
				t.partOrder = append(t.partOrder, rID)
				evts = append(evts, SSEEvent{Type: "message.part.updated", Properties: map[string]interface{}{"part": clonePart(*part)}})
			}
			t.appendPartText(part, delta)
			evts = append(evts, SSEEvent{
				Type: "message.part.delta",
				Properties: map[string]interface{}{
					"sessionID": t.sessionID,
					"messageID": t.messageID,
					"partID":    rID,
					"field":     "text",
					"delta":     delta,
				},
			})
			return evts

		case "text_delta":
			delta := env.Event.Delta.Text
			if delta == "" {
				return nil
			}
			evts := t.closeActiveClaudeReasoning(now)
			if strings.TrimSpace(delta) != "" {
				t.hasTextPart = true
			}
			txtID := t.currentClaudeTextPartID()
			part, exists := t.partsByID[txtID]
			if !exists {
				part = &MessagePart{
					ID:        txtID,
					SessionID: t.sessionID,
					MessageID: t.messageID,
					Type:      "text",
					Text:      "",
					Time:      &PartTime{Start: startMs},
				}
				t.partsByID[txtID] = part
				t.partOrder = append(t.partOrder, txtID)
				evts = append(evts, SSEEvent{Type: "message.part.updated", Properties: map[string]interface{}{"part": clonePart(*part)}})
			}
			t.appendPartText(part, delta)
			evts = append(evts, SSEEvent{
				Type: "message.part.delta",
				Properties: map[string]interface{}{
					"sessionID": t.sessionID,
					"messageID": t.messageID,
					"partID":    txtID,
					"field":     "text",
					"delta":     delta,
				},
			})
			return evts
		}
		return nil

	case "assistant":
		if env.Message == nil {
			return nil
		}
		// Claude Code and CodeBuddy emit a separate "assistant" snapshot per
		// content block (each with len(content) == 1 at slice index 0), while
		// stream_event uses the API block index across thinking/text/tool_use.
		msgID := firstNonEmptyStr(env.Message.ID, env.APIMessageID)
		t.advanceClaudeMessage(msgID, false)
		var infoUpdated bool
		if env.Message.Model != "" && t.MsgInfo.ModelID == "" {
			t.MsgInfo.ModelID = env.Message.Model
			infoUpdated = true
		}
		if t.noteClaudeMsgUsage(msgID, env.Message.Usage) {
			infoUpdated = true
		}
		var evts []SSEEvent
		if infoUpdated {
			evts = append(evts, SSEEvent{Type: "message.updated", Properties: map[string]interface{}{"info": t.MsgInfo}})
		}
		for idx, blk := range env.Message.Content {
			switch blk.Type {
			case "thinking":
				if strings.TrimSpace(blk.Thinking) == "" {
					continue
				}
				rID := t.currentClaudeReasonPartID()
				if existing, exists := t.partsByID[rID]; exists {
					start := t.startedAtMs
					end := now
					if existing.Time != nil {
						if existing.Time.Start > 0 {
							start = existing.Time.Start
						}
						if existing.Time.End > 0 {
							end = existing.Time.End
						}
					}
					t.setPartText(existing, blk.Thinking)
					existing.Time = &PartTime{Start: start, End: end}
					evts = append(evts, SSEEvent{Type: "message.part.updated", Properties: map[string]interface{}{"part": clonePart(*existing)}})
				} else {
					part := MessagePart{
						ID:        rID,
						SessionID: t.sessionID,
						MessageID: t.messageID,
						Type:      "reasoning",
						Text:      blk.Thinking,
						Time:      &PartTime{Start: t.startedAtMs, End: now},
					}
					t.partsByID[rID] = &part
					t.partOrder = append(t.partOrder, rID)
					evts = append(evts, SSEEvent{Type: "message.part.updated", Properties: map[string]interface{}{"part": part}})
				}
			case "text":
				if strings.TrimSpace(blk.Text) == "" {
					continue
				}
				evts = append(evts, t.closeActiveClaudeReasoning(now)...)
				t.hasTextPart = true
				txtID := t.currentClaudeTextPartID()
				if existing, exists := t.partsByID[txtID]; exists {
					start := t.startedAtMs
					if existing.Time != nil && existing.Time.Start > 0 {
						start = existing.Time.Start
					}
					t.setPartText(existing, blk.Text)
					existing.Time = &PartTime{Start: start, End: now}
					evts = append(evts, SSEEvent{Type: "message.part.updated", Properties: map[string]interface{}{"part": clonePart(*existing)}})
				} else {
					part := MessagePart{
						ID:        txtID,
						SessionID: t.sessionID,
						MessageID: t.messageID,
						Type:      "text",
						Text:      blk.Text,
						Time:      &PartTime{Start: t.startedAtMs, End: now},
					}
					t.partsByID[txtID] = &part
					t.partOrder = append(t.partOrder, txtID)
					evts = append(evts, SSEEvent{Type: "message.part.updated", Properties: map[string]interface{}{"part": part}})
				}
			case "tool_use":
				evts = append(evts, t.closeActiveClaudeReasoning(now)...)
				callID := blk.ID
				if callID == "" {
					callID = fmt.Sprintf("call_%s_%d", t.messageID, idx)
				}
				partID := "prt_tool_" + callID
				normTool, title, cleanInput := normalizeRunnerTool(blk.Name, blk.Input)
				part := MessagePart{
					ID:        partID,
					SessionID: t.sessionID,
					MessageID: t.messageID,
					Type:      "tool",
					Tool:      normTool,
					CallID:    callID,
					State: &ToolState{
						Status: "running",
						Input:  cleanInput,
						Title:  title,
						Time:   &PartTime{Start: now},
					},
				}
				t.partsByID[partID] = &part
				t.partOrder = append(t.partOrder, partID)
				if isClaudeSubagentTool(blk.Name) {
					evts = append(evts, t.startClaudeSubagent(callID, partID, blk.Input, now)...)
				} else {
					t.handleClaudeSubagentControlToolUse(callID, blk.Name, blk.Input)
				}
				evts = append(evts, partUpdated(part))
			}
		}
		return evts

	case "user":
		if env.Message == nil {
			return nil
		}
		t.claudeMessageID = ""
		t.claudeReasonPartID = ""
		t.claudeTextPartID = ""
		t.stepStartMs = make(map[int]int64)
		var evts []SSEEvent
		for _, blk := range env.Message.Content {
			if blk.Type != "tool_result" || blk.ToolUseID == "" {
				continue
			}
			if task := t.claudeTasks[blk.ToolUseID]; task != nil {
				evts = append(evts, t.handleClaudeSubagentToolResult(task, claudeToolResultText(blk.Content), env.ToolUseResult, blk.IsError, now)...)
				continue
			}
			partID := "prt_tool_" + blk.ToolUseID
			part, exists := t.partsByID[partID]
			if !exists || part.State == nil {
				evts = append(evts, t.handleClaudeSubagentControlToolResult(blk.ToolUseID, blk.IsError, now)...)
				continue
			}
			startMs := now
			if part.State.Time != nil && part.State.Time.Start > 0 {
				startMs = part.State.Time.Start
			}
			outStr := ""
			if s, ok := blk.Content.(string); ok {
				outStr = s
			} else if raw, err := json.Marshal(blk.Content); err == nil {
				outStr = string(raw)
			}
			if blk.IsError {
				part.State.Status = "error"
				part.State.Error = outStr
			} else {
				part.State.Status = "completed"
				part.State.Output = outStr
			}
			normalizeQuestionToolResult(part.Tool, &part.State.Status, &part.State.Output, &part.State.Error)
			part.State.Time = &PartTime{Start: startMs, End: now}
			evts = append(evts, SSEEvent{Type: "message.part.updated", Properties: map[string]interface{}{"part": clonePart(*part)}})
			evts = append(evts, t.handleClaudeSubagentControlToolResult(blk.ToolUseID, blk.IsError, now)...)
		}
		return evts

	case "result":
		t.turnFinished = true
		t.MsgInfo.Time.Completed = now
		t.applyClaudeResultUsage(env)
		evts := t.finishClaudeSubagents(env.IsError, now)
		evts = append(evts, t.closeAllChildren(env.IsError, now)...)
		if env.IsError {
			errMsg := strings.TrimSpace(env.Result)
			if errMsg == "" {
				errMsg = strings.TrimSpace(env.Error)
			}
			if errMsg == "" {
				errMsg = t.lastClaudeErrorText()
			}
			if errMsg == "" {
				errMsg = t.defaultCLIErrorMessage()
			}
			msgErr := newClassifiedMessageError("RunnerError", errMsg, 0)
			t.MsgInfo.Error = msgErr
			t.MsgInfo.Finish = "error"
			evts = append(evts,
				SSEEvent{Type: "message.updated", Properties: map[string]interface{}{"info": t.MsgInfo}},
				SSEEvent{Type: "session.error", Properties: map[string]interface{}{"sessionID": t.sessionID, "error": msgErr}},
				SSEEvent{Type: "session.status", Properties: map[string]interface{}{"sessionID": t.sessionID, "status": SessionStatus{Type: "idle"}}},
			)
			return evts
		}
		if !t.hasTextPart && strings.TrimSpace(env.Result) != "" {
			txtID := fmt.Sprintf("prt_%s_text_final", t.messageID)
			part := MessagePart{
				ID:        txtID,
				SessionID: t.sessionID,
				MessageID: t.messageID,
				Type:      "text",
				Text:      env.Result,
				Time:      &PartTime{Start: t.startedAtMs, End: now},
			}
			t.partsByID[txtID] = &part
			t.partOrder = append(t.partOrder, txtID)
			evts = append(evts, SSEEvent{Type: "message.part.updated", Properties: map[string]interface{}{"part": part}})
		}
		t.MsgInfo.Finish = "stop"
		evts = append(evts,
			SSEEvent{Type: "message.updated", Properties: map[string]interface{}{"info": t.MsgInfo}},
			SSEEvent{Type: "session.status", Properties: map[string]interface{}{"sessionID": t.sessionID, "status": SessionStatus{Type: "idle"}}},
			SSEEvent{Type: "session.idle", Properties: map[string]interface{}{"sessionID": t.sessionID}},
		)
		return evts
	}
	return nil
}

func (t *TurnTranslator) lastClaudeErrorText() string {
	if t.claudeTextPartID != "" {
		if p := t.partsByID[t.claudeTextPartID]; p != nil && p.Type == "text" {
			if txt := strings.TrimSpace(p.Text); txt != "" {
				return txt
			}
		}
	}
	for _, p := range t.partsByID {
		if p != nil && p.Type == "tool" {
			return ""
		}
	}
	if len(t.subagentOrder) > 0 || len(t.claudeTasks) > 0 || len(t.childOrder) > 0 {
		return ""
	}
	for i := len(t.partOrder) - 1; i >= 0; i-- {
		if p := t.partsByID[t.partOrder[i]]; p != nil && p.Type == "text" {
			if txt := strings.TrimSpace(p.Text); txt != "" {
				return txt
			}
		}
	}
	return ""
}

func (t *TurnTranslator) defaultCLIErrorMessage() string {
	switch t.runtime {
	case string(RuntimeQoder):
		return "Qoder CLI execution failed"
	case string(RuntimeCodeBuddy):
		return "CodeBuddy CLI execution failed"
	default:
		return "Claude Code CLI execution failed"
	}
}

func normalizeRunnerTool(rawName string, rawParams map[string]interface{}) (normTool, title string, clean map[string]interface{}) {
	clean = make(map[string]interface{})
	for k, v := range rawParams {
		clean[k] = v
	}
	if fp := firstString(clean["AbsolutePath"], clean["absolute_path"], clean["TargetFile"], clean["Path"], clean["SearchPath"], clean["DirectoryPath"], clean["dir_path"], clean["dirPath"], clean["file_path"], clean["path"]); fp != "" {
		clean["filePath"] = fp
	} else if multi := stringList(clean["paths"]); len(multi) > 0 {
		clean["filePath"] = multi[0]
	}
	if cmd := firstString(clean["CommandLine"], clean["command"], clean["cmd"]); cmd != "" {
		clean["command"] = cmd
	}
	if u := firstString(clean["url"], clean["Url"], clean["URL"]); u != "" && clean["url"] == nil {
		clean["url"] = u
	}
	if pat := firstString(clean["pattern"], clean["Pattern"], clean["query"], clean["Query"], clean["SearchQuery"]); pat != "" && clean["pattern"] == nil {
		clean["pattern"] = pat
	}
	lower := strings.ToLower(strings.TrimSpace(rawName))
	switch lower {
	case "view_file", "read", "read_file", "read_many_files", "read_resource", "read_file_content", "open_file":
		normTool = "read"
	case "write_to_file", "write_file", "write", "create_file":
		normTool = "write"
	case "replace_file_content", "multi_replace_file_content", "sed_file", "edit", "edit_file", "replace", "str_replace", "str_replace_editor", "notebook_edit":
		normTool = "edit"
	case "patch", "apply_patch":
		normTool = "patch"
	case "run_command", "run_shell_command", "bash", "shell", "terminal", "cmd_command", "cmd", "command", "powershell", "pwsh", "execute_command":
		normTool = "bash"
	case "grep_search", "search_file_content", "grep", "ripgrep", "rg", "search_file", "search":
		normTool = "grep"
	case "find_by_name", "find", "list", "ls", "list_dir", "list_directory", "list_files", "list_resources", "glob":
		normTool = "glob"
	case "search_web", "google_web_search", "web_search", "websearch":
		normTool = "websearch"
	case "read_url_content", "web_fetch", "webfetch", "fetch_url":
		normTool = "webfetch"
	case "invoke_subagent", "define_subagent", "spawn_agent", "task", "agent":
		normTool = "task"
	case "browser_subagent":
		normTool = "task"
	case "schedule", "wait", "wait_5_seconds":
		normTool = "agent_wait"
	case "manage_subagents":
		normTool = "agent_status"
	case "todowrite", "todo_write", "write_todos", "update_steps", "update_plan":
		normTool = "todowrite"
		if todos := normalizeRunnerTodos(clean); len(todos) > 0 {
			clean["todos"] = todos
			delete(clean, "steps")
			delete(clean, "plan")
			delete(clean, "items")
		}
	case "taskcreate", "taskupdate", "tasklist":
		// Qoder's task board tools are not TodoWrite; keep them distinct so the
		// timeline still shows them as work steps.
		normTool = lower
	case "question", "ask_question", "askuserquestion", "ask_user_question", "ask_user":
		normTool = "question"
		if qs := normalizeRunnerQuestions(clean); len(qs) > 0 {
			clean["questions"] = qs
		}
	default:
		normTool = lower
		if normTool == "" {
			normTool = "tool"
		}
	}
	title = firstString(clean["toolSummary"], clean["toolAction"], clean["description"], clean["Prompt"], clean["Action"])
	// A bare tool identifier is not a description: Antigravity steps often carry
	// no toolSummary, and echoing "run_command" would defeat the UI's localized
	// label. Leave the title empty so the frontend falls back to command/path.
	if title != "" && (strings.EqualFold(title, rawName) || isBareToolIdentifier(title)) {
		title = ""
	}
	if title == "" {
		title = mcpToolFallbackTitle(normTool, clean)
	}
	return normTool, title, clean
}

func mcpToolFallbackTitle(normTool string, clean map[string]interface{}) string {
	switch normTool {
	case "call_mcp_tool", "mcp_call_tool":
		srv := firstString(clean["ServerName"], clean["serverName"], clean["server_name"], clean["server"])
		tn := firstString(clean["ToolName"], clean["toolName"], clean["tool_name"], clean["tool"])
		if srv != "" && tn != "" {
			return srv + ":" + tn
		}
		return firstNonEmptyStr(tn, srv)
	case "mcp_list_tools":
		srv := firstString(clean["server"], clean["ServerName"], clean["serverName"], clean["server_name"])
		tn := firstString(clean["tool"], clean["ToolName"], clean["toolName"], clean["tool_name"])
		if srv != "" && tn != "" {
			return srv + ":" + tn
		}
		return srv
	}
	if strings.HasPrefix(normTool, "mcp__") {
		rest := strings.TrimPrefix(normTool, "mcp__")
		if sep := strings.Index(rest, "__"); sep > 0 && sep+2 < len(rest) {
			return rest[:sep] + ":" + rest[sep+2:]
		}
		return rest
	}
	return ""
}

// isBareToolIdentifier reports snake_case, dot- or camel-free tool names such as
// read_file, run_command or apply_patch (English prose titles never carry "_").
func isBareToolIdentifier(v string) bool {
	v = strings.TrimSpace(v)
	if v == "" {
		return false
	}
	hasLetter := false
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case c >= 'a' && c <= 'z':
			hasLetter = true
		case c == '_' || c >= '0' && c <= '9':
		default:
			return false
		}
	}
	return hasLetter && strings.Contains(v, "_")
}

func firstString(vals ...interface{}) string {
	for _, v := range vals {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}
