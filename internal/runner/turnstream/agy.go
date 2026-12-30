package turnstream

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

type agyStepUpdate struct {
	ConversationID  string  `json:"conversation_id"`
	StepIndex       int     `json:"step_index"`
	State           string  `json:"state"`
	StepType        string  `json:"step_type"`
	TextDelta       string  `json:"text_delta"`
	Thinking        string  `json:"thinking"`
	ThinkingDelta   string  `json:"thinking_delta"`
	DurationSeconds float64 `json:"duration_seconds"`
	ToolName        string  `json:"tool_name"`
	ToolInfo        *struct {
		Name       string                 `json:"name"`
		Parameters map[string]interface{} `json:"parameters"`
		Output     string                 `json:"output"`
		Error      *struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	} `json:"tool_info"`
	SubagentInfo *agySubagentInfo `json:"subagent_info"`
	Usage        *agyUsage        `json:"usage"`
}

type agyResult struct {
	ConversationID  string            `json:"conversation_id"`
	Status          string            `json:"status"`
	Response        string            `json:"response"`
	Error           string            `json:"error"`
	DurationSeconds float64           `json:"duration_seconds"`
	NumTurns        int               `json:"num_turns"`
	Usage           *agyUsage         `json:"usage"`
	DeniedActions   []agyDeniedAction `json:"denied_actions"`
}

type agyRawEvent struct {
	Event          string `json:"event"`
	ConversationID string `json:"conversation_id"`
	Init           *struct {
		Model          string `json:"model"`
		CWD            string `json:"cwd"`
		PermissionMode string `json:"permission_mode"`
	} `json:"init"`
	StepUpdate *agyStepUpdate `json:"step_update"`
	Result     *agyResult     `json:"result"`
}

type agyUsage struct {
	InputTokens     int `json:"input_tokens"`
	OutputTokens    int `json:"output_tokens"`
	ThinkingTokens  int `json:"thinking_tokens"`
	CacheReadTokens int `json:"cache_read_tokens"`
	TotalTokens     int `json:"total_tokens"`
}

func (u agyUsage) empty() bool {
	return u.InputTokens == 0 && u.OutputTokens == 0 && u.ThinkingTokens == 0 && u.CacheReadTokens == 0 && u.TotalTokens == 0
}

// normalizedOutputTokens returns non-thinking output tokens so Hoxi's disjoint
// Output and Reasoning buckets do not double-count thinking_tokens.
// Antigravity's stream-json and brain transcripts report output_tokens inclusive
// of thinking_tokens (total_tokens == input_tokens + output_tokens). When
// total_tokens explicitly equals input + output + thinking (with or without
// cache_read_tokens), output_tokens is already disjoint and kept as-is.
func (u agyUsage) normalizedOutputTokens() int {
	out := max(0, u.OutputTokens)
	th := max(0, u.ThinkingTokens)
	if th == 0 || out < th {
		return out
	}
	in := max(0, u.InputTokens)
	cache := max(0, u.CacheReadTokens)
	if u.TotalTokens > 0 && (u.TotalTokens == in+out+th || u.TotalTokens == in+cache+out+th) {
		return out
	}
	return out - th
}

// contextTokens returns the single-step context window occupancy for an agy
// LLM call. Antigravity's stream-json sets total_tokens = input_tokens +
// output_tokens (where output_tokens already includes thinking_tokens) and
// omits cache_read_tokens, so the true context occupancy is
// input_tokens + cache_read_tokens + normalized_output + thinking_tokens.
func (u agyUsage) contextTokens() int {
	in := max(0, u.InputTokens)
	cache := max(0, u.CacheReadTokens)
	out := u.normalizedOutputTokens() + max(0, u.ThinkingTokens)
	return max(u.TotalTokens, in+cache+out)
}

func parseAgyParentStepKey(key string) (int, bool) {
	rest, ok := strings.CutPrefix(key, "step:")
	if !ok || rest == "" {
		return 0, false
	}
	step, err := strconv.Atoi(rest)
	if err != nil || step < 0 {
		return 0, false
	}
	return step, true
}

func (t *TurnTranslator) feedAgyLine(line string) []SSEEvent {
	var env agyRawEvent
	if err := json.Unmarshal([]byte(line), &env); err != nil {
		return nil
	}
	t.lastActivityMs = time.Now().UnixMilli()
	if !t.noteAgyConversation(env.ConversationID) {
		return nil
	}

	switch env.Event {
	case "init":
		if env.Init != nil && env.Init.Model != "" && (t.MsgInfo.ModelID == "" || strings.EqualFold(t.MsgInfo.ModelID, "auto")) {
			t.MsgInfo.ModelID = env.Init.Model
			return []SSEEvent{{Type: "message.updated", Properties: map[string]interface{}{"info": t.MsgInfo}}}
		}
		return nil

	case "step_update":
		su := env.StepUpdate
		if su == nil {
			return nil
		}
		now := time.Now().UnixMilli()
		// Step indexes are per conversation; never let another one's steps
		// overwrite the parent's parts.
		if !t.noteAgyConversation(su.ConversationID) {
			return t.noteSubagentStep(su, now)
		}
		if _, ok := t.stepStartMs[su.StepIndex]; !ok {
			t.stepStartMs[su.StepIndex] = now
		}
		t.agyFinalResponseDone = false
		t.agyFinalResponseStep = 0
		prefixEvts := t.markEarlierAgyTextPartsTransitional(su.StepIndex)

		switch su.StepType {
		case "agent_response":
			return append(prefixEvts, t.handleAgyAgentResponse(su, now)...)
		case "subagent":
			t.agyTrailingEmptyResponse = false
			return append(prefixEvts, t.handleAgySubagentStep(su, now)...)
		case "tool":
			t.agyTrailingEmptyResponse = false
			if isAgySubagentDispatch(su) {
				return append(prefixEvts, t.handleAgySubagentStep(su, now)...)
			}
			return append(prefixEvts, t.handleAgyToolStep(su, now)...)
		case "system_message":
			if su.State != "DONE" {
				return prefixEvts
			}
			return append(prefixEvts, t.handleAgySystemMessage(su, now)...)
		}
		return prefixEvts

	case "result":
		res := env.Result
		if res == nil {
			return nil
		}
		if !t.noteAgyConversation(res.ConversationID) {
			return nil
		}
		return t.handleAgyResult(res)
	}
	return nil
}

func (t *TurnTranslator) handleAgyAgentResponse(su *agyStepUpdate, now int64) []SSEEvent {
	t.agyFinalResponseDone = false
	t.agyFinalResponseStep = 0
	var evts []SSEEvent
	startMs := t.stepStartMs[su.StepIndex]
	endMs := now
	if su.DurationSeconds > 0 {
		if calcStart := endMs - int64(su.DurationSeconds*1000); calcStart > 0 && calcStart < startMs {
			startMs = calcStart
		}
	}

	// 1. Handle reasoning/thinking
	rID := fmt.Sprintf("prt_%s_reason_%d", t.messageID, su.StepIndex)
	txtID := fmt.Sprintf("prt_%s_text_%d", t.messageID, su.StepIndex)
	existingThink := ""
	if rPart, exists := t.partsByID[rID]; exists {
		existingThink = rPart.Text
	}
	thinkDelta := su.ThinkingDelta
	var replaceThink string
	if thinkDelta == "" {
		fullThink := su.Thinking
		if fullThink == "" && su.State == "DONE" && t.LookupThink != nil && t.externalID != "" {
			fullThink = t.LookupThink(t.externalID, su.StepIndex)
		}
		if suffix, ok := agyThinkingMissingSuffix(existingThink, fullThink); ok {
			thinkDelta = suffix
		} else if fullThink != "" && !strings.Contains(existingThink, strings.TrimSpace(fullThink)) {
			replaceThink = fullThink
		}
	}
	if replaceThink != "" {
		if rPart, exists := t.partsByID[rID]; exists {
			rPart.Text = replaceThink
			evts = append(evts, SSEEvent{Type: "message.part.updated", Properties: map[string]interface{}{"part": clonePart(*rPart)}})
		}
	}
	if thinkDelta != "" {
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
			t.insertPartOrderBefore(rID, txtID)
			evts = append(evts, SSEEvent{Type: "message.part.updated", Properties: map[string]interface{}{"part": clonePart(*part)}})
		}
		t.appendPartText(part, thinkDelta)
		evts = append(evts, SSEEvent{
			Type: "message.part.delta",
			Properties: map[string]interface{}{
				"sessionID": t.sessionID,
				"messageID": t.messageID,
				"partID":    rID,
				"field":     "text",
				"delta":     thinkDelta,
			},
		})
	}
	if su.TextDelta != "" || su.State == "DONE" {
		if rPart, exists := t.partsByID[rID]; exists && (rPart.Time == nil || rPart.Time.End == 0) {
			rStart := startMs
			if rPart.Time != nil && rPart.Time.Start > 0 && rPart.Time.Start < rStart {
				rStart = rPart.Time.Start
			}
			rEnd := endMs
			if txtPart, hasTxt := t.partsByID[txtID]; hasTxt && txtPart.Time != nil && txtPart.Time.Start > rStart && txtPart.Time.Start <= endMs {
				rEnd = txtPart.Time.Start
			}
			rPart.Time = &PartTime{Start: rStart, End: rEnd}
			evts = append(evts, SSEEvent{Type: "message.part.updated", Properties: map[string]interface{}{"part": clonePart(*rPart)}})
		}
	}

	// 2. Handle text delta
	if su.TextDelta != "" {
		if strings.TrimSpace(su.TextDelta) != "" {
			t.hasTextPart = true
		}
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
		t.appendPartText(part, su.TextDelta)
		evts = append(evts, SSEEvent{
			Type: "message.part.delta",
			Properties: map[string]interface{}{
				"sessionID": t.sessionID,
				"messageID": t.messageID,
				"partID":    txtID,
				"field":     "text",
				"delta":     su.TextDelta,
			},
		})
	}
	if part, exists := t.partsByID[txtID]; exists && strings.TrimSpace(part.Text) != "" {
		t.agyTrailingEmptyResponse = false
	} else {
		t.agyTrailingEmptyResponse = true
	}
	if su.State == "DONE" {
		var tokensUpdated bool
		if su.Usage != nil {
			tokensUpdated = t.noteAgyStepUsage(fmt.Sprintf("step:%d", su.StepIndex), *su.Usage)
		}
		if part, exists := t.partsByID[txtID]; exists {
			txtStart := startMs
			if _, hasReason := t.partsByID[rID]; hasReason && part.Time != nil && part.Time.Start > txtStart && part.Time.Start <= endMs {
				txtStart = part.Time.Start
			}
			part.Time = &PartTime{Start: txtStart, End: endMs}
			if strings.TrimSpace(part.Text) != "" && !isAgyTransitionalTextPart(*part) {
				t.agyFinalResponseDone = true
				t.agyFinalResponseStep = su.StepIndex
			}
			evts = append(evts, SSEEvent{Type: "message.part.updated", Properties: map[string]interface{}{"part": clonePart(*part)}})
		}
		if tokensUpdated {
			evts = append(evts, SSEEvent{Type: "message.updated", Properties: map[string]interface{}{"info": t.MsgInfo}})
		}
	}
	return evts
}

func (t *TurnTranslator) noteAgyStepUsage(key string, u agyUsage) bool {
	if u.empty() {
		return false
	}
	t.agyStepUsage[key] = u
	var in, out, reasoning, cacheRead int
	latestStep := -1
	var latestParentUsage agyUsage
	var fallbackContext int
	for k, s := range t.agyStepUsage {
		in += max(0, s.InputTokens)
		out += s.normalizedOutputTokens()
		reasoning += max(0, s.ThinkingTokens)
		cacheRead += max(0, s.CacheReadTokens)
		if stepIdx, ok := parseAgyParentStepKey(k); ok && stepIdx >= latestStep {
			latestStep = stepIdx
			latestParentUsage = s
		} else if !strings.HasPrefix(k, "sub:") {
			if ctx := s.contextTokens(); ctx > fallbackContext {
				fallbackContext = ctx
			}
		}
	}
	total := latestParentUsage.contextTokens()
	if total == 0 {
		total = fallbackContext
	}
	if total == 0 {
		total = in + out + reasoning + cacheRead
	}
	tokens := &MessageTokens{
		Total:     total,
		Input:     in,
		Output:    out,
		Reasoning: reasoning,
	}
	tokens.Cache.Read = cacheRead
	if messageTokensEqual(t.MsgInfo.Tokens, tokens) {
		return false
	}
	t.MsgInfo.Tokens = tokens
	return true
}

func agyThinkingMissingSuffix(existing, full string) (string, bool) {
	if strings.TrimSpace(full) == "" {
		return "", true
	}
	if existing == "" {
		return full, true
	}
	if existing == full || strings.TrimSpace(existing) == strings.TrimSpace(full) {
		return "", true
	}
	if strings.HasPrefix(full, existing) {
		return full[len(existing):], true
	}
	if trimLeft := strings.TrimLeft(existing, " \t\r\n"); trimLeft != "" && strings.HasPrefix(full, trimLeft) {
		return full[len(trimLeft):], true
	}
	if trimBoth := strings.TrimSpace(existing); trimBoth != "" && strings.HasPrefix(full, trimBoth) {
		return full[len(trimBoth):], true
	}
	if strings.HasPrefix(strings.TrimSpace(existing), strings.TrimSpace(full)) {
		return "", true
	}
	return "", false
}

func (t *TurnTranslator) backfillAgyPrecedingThinking(toolStep int, endMs int64) []SSEEvent {
	if toolStep <= 1 || t.LookupThink == nil || t.externalID == "" {
		return nil
	}
	plannerStep := toolStep - 1
	rID := fmt.Sprintf("prt_%s_reason_%d", t.messageID, plannerStep)
	if _, exists := t.partsByID[rID]; exists {
		return nil
	}
	if _, isTool := t.partsByID[fmt.Sprintf("prt_%s_tool_%d", t.messageID, plannerStep)]; isTool {
		return nil
	}
	think := t.LookupThink(t.externalID, plannerStep)
	if think == "" {
		return nil
	}
	startMs := t.stepStartMs[plannerStep]
	if startMs <= 0 || startMs > endMs {
		startMs = endMs
	}
	part := &MessagePart{
		ID:        rID,
		SessionID: t.sessionID,
		MessageID: t.messageID,
		Type:      "reasoning",
		Text:      think,
		Time:      &PartTime{Start: startMs, End: endMs},
	}
	t.partsByID[rID] = part
	t.insertPartOrderBefore(rID, fmt.Sprintf("prt_%s_text_%d", t.messageID, plannerStep))
	return []SSEEvent{{Type: "message.part.updated", Properties: map[string]interface{}{"part": clonePart(*part)}}}
}

func (t *TurnTranslator) handleAgyToolStep(su *agyStepUpdate, now int64) []SSEEvent {
	var evts []SSEEvent
	startMs := t.stepStartMs[su.StepIndex]
	evts = append(evts, t.backfillAgyPrecedingThinking(su.StepIndex, startMs)...)
	partID := fmt.Sprintf("prt_%s_tool_%d", t.messageID, su.StepIndex)
	callID := fmt.Sprintf("call_%s_%d", t.messageID, su.StepIndex)
	rawName := su.ToolName
	var rawParams map[string]interface{}
	var output, errMsg string
	if su.ToolInfo != nil {
		if rawName == "" {
			rawName = su.ToolInfo.Name
		}
		rawParams = su.ToolInfo.Parameters
		output = su.ToolInfo.Output
		if su.ToolInfo.Error != nil {
			errMsg = su.ToolInfo.Error.Message
		}
	}
	if existing, ok := t.partsByID[partID]; ok && existing.State != nil && len(existing.State.Input) > 0 {
		rawParams = mergeAgyEditParams(rawParams, existing.State.Input)
		if existing.Tool == "write" && strings.EqualFold(strings.TrimSpace(rawName), "edit_file") {
			rawName = "write_file"
		}
	}
	if t.editPayloads != nil && agyEditPayloadNames[strings.ToLower(strings.TrimSpace(rawName))] && agyParamsLackEditPayload(rawParams) {
		if name, full := t.editPayloads.lookup(su.StepIndex, rawParams, su.State == "DONE"); full != nil {
			rawParams = mergeAgyEditParams(rawParams, full)
			// Stdout names every edit step edit_file, even the writes, so the
			// planned call is what distinguishes creating a file from editing one.
			if name != "" {
				rawName = name
			}
		}
	} else if t.editPayloads != nil && strings.EqualFold(strings.TrimSpace(rawName), "run_command") &&
		firstString(rawParams["toolSummary"], rawParams["toolAction"], rawParams["description"]) == "" {
		if planned := t.editPayloads.lookupCommandSummary(su.StepIndex, rawParams); planned != nil {
			rawParams = mergeAgyEditParams(rawParams, planned)
		}
	} else if t.editPayloads != nil && strings.EqualFold(strings.TrimSpace(rawName), "send_message") &&
		firstString(rawParams["Recipient"], rawParams["recipient"]) == "" {
		if planned := t.editPayloads.lookupPlannedToolArgs(su.StepIndex, "send_message"); planned != nil {
			rawParams = mergeAgyEditParams(rawParams, planned)
		}
	} else if t.editPayloads != nil && strings.EqualFold(strings.TrimSpace(rawName), "manage_subagents") &&
		firstString(rawParams["Action"], rawParams["action"]) == "" {
		if planned := t.editPayloads.lookupPlannedToolArgs(su.StepIndex, "manage_subagents"); planned != nil {
			rawParams = mergeAgyEditParams(rawParams, planned)
		}
	} else if t.editPayloads != nil && strings.EqualFold(strings.TrimSpace(rawName), "manage_task") &&
		firstString(rawParams["Action"], rawParams["action"]) == "" {
		if planned := t.editPayloads.lookupPlannedToolArgs(su.StepIndex, "manage_task"); planned != nil {
			rawParams = mergeAgyEditParams(rawParams, planned)
		}
	} else if t.editPayloads != nil && strings.EqualFold(strings.TrimSpace(rawName), "call_mcp_tool") &&
		agyParamsLackMCPPayload(rawParams) {
		wait := firstString(rawParams["ToolName"], rawParams["toolName"], rawParams["tool_name"], rawParams["tool"]) == ""
		if planned := t.editPayloads.lookupPlannedToolArgsWithWait(su.StepIndex, "call_mcp_tool", wait); planned != nil {
			rawParams = mergeAgyEditParams(rawParams, planned)
		}
	}
	normTool, title, cleanInput := normalizeRunnerTool(rawName, rawParams)
	part, exists := t.partsByID[partID]
	var prevState *ToolState
	if exists && part != nil {
		prevState = part.State
	}
	endMs := now
	if su.DurationSeconds > 0 {
		endMs = startMs + int64(su.DurationSeconds*1000)
		if endMs <= startMs {
			endMs = startMs + 1
		}
	} else if prevState != nil && (prevState.Status == "completed" || prevState.Status == "error") &&
		prevState.Time != nil && prevState.Time.End > 0 {
		// Late duplicate DONE/ERROR step_update replays from agy often omit
		// duration_seconds; keep the original completion timestamp so ToolCard
		// elapsed time does not jump to the end of the entire turn.
		endMs = prevState.Time.End
	}

	if !exists {
		pendingPart := MessagePart{
			ID:        partID,
			SessionID: t.sessionID,
			MessageID: t.messageID,
			Type:      "tool",
			Tool:      normTool,
			CallID:    callID,
			State: &ToolState{
				Status: "pending",
				Input:  cleanInput,
				Title:  title,
				Time:   &PartTime{Start: startMs},
			},
		}
		t.partsByID[partID] = &pendingPart
		t.partOrder = append(t.partOrder, partID)
		part = &pendingPart
		if su.State != "PENDING" {
			evts = append(evts, SSEEvent{Type: "message.part.updated", Properties: map[string]interface{}{"part": clonePart(*part)}})
		}
	}

	status := "running"
	partTime := &PartTime{Start: startMs}
	switch su.State {
	case "PENDING":
		status = "pending"
	case "ACTIVE":
		status = "running"
	case "DONE":
		status = "completed"
		partTime = &PartTime{Start: startMs, End: endMs}
	case "ERROR":
		status = "error"
		partTime = &PartTime{Start: startMs, End: endMs}
		if errMsg == "" {
			errMsg = "tool execution failed"
		}
	}
	if prevState != nil && prevState.Status == status && strings.TrimSpace(output) == "" && strings.TrimSpace(prevState.Output) != "" {
		output = prevState.Output
	}
	normalizeQuestionToolResult(normTool, &status, &output, &errMsg)

	part.Tool = normTool
	part.State = &ToolState{
		Status: status,
		Input:  cleanInput,
		Output: output,
		Title:  title,
		Error:  errMsg,
		Time:   partTime,
	}
	if normTool == "agent_wait" && t.hasWaitingSubagents() {
		part.State.Metadata = map[string]interface{}{"waitingFor": "subagents"}
	}
	if status == "completed" && errMsg == "" {
		t.applyAgyToolDoneLifecycle(part, normTool, rawParams, output, su.StepIndex, startMs)
	}
	evts = append(evts, SSEEvent{Type: "message.part.updated", Properties: map[string]interface{}{"part": clonePart(*part)}})
	if status == "completed" && errMsg == "" {
		evts = append(evts, t.handleAgySubagentControlTool(rawName, rawParams, now)...)
		evts = append(evts, t.handleAgyBackgroundTaskControlTool(rawName, rawParams, now)...)
	}
	return evts
}

func (t *TurnTranslator) handleAgyResult(res *agyResult) []SSEEvent {
	t.turnFinished = true
	now := time.Now().UnixMilli()
	var evts []SSEEvent

	isErr := res.Status == "ERROR" && !t.isStaleAgyResultErrorLocked(res)
	t.MsgInfo.Time.Completed = now
	evts = append(evts, t.finishAgySubagents(isErr, now)...)
	evts = append(evts, t.finishAgyBackgroundTasks(isErr, now)...)
	evts = append(evts, t.closeAllChildren(isErr, now)...)
	// On resumed conversations (`--conversation <id>`), `result.usage` reports the
	// cumulative total across the entire conversation since step 0, and on errors
	// or interruptions it reports all zeros. Prefer the per-step usage accumulated
	// during this turn, falling back to `result.usage` only when no step usage was seen.
	if len(t.agyStepUsage) == 0 && res.Usage != nil {
		t.noteAgyStepUsage("result", *res.Usage)
	}

	var deniedNotice string
	if len(res.DeniedActions) > 0 {
		var deniedInfo agyDeniedActionDetail
		deniedNotice, deniedInfo = t.buildAgyDeniedNotice(res.DeniedActions)
		evts = append(evts, t.settleAgyDeniedBatchTools(res.DeniedActions, deniedInfo, now)...)
	}

	if !t.hasVisibleFinalAgyTextLocked() && strings.TrimSpace(res.Response) != "" && !t.hasMatchingAgyTextLocked(res.Response) {
		evts = append(evts, t.clearWhitespaceTextPartsLocked()...)
		txtID := fmt.Sprintf("prt_%s_text_final", t.messageID)
		part := MessagePart{
			ID:        txtID,
			SessionID: t.sessionID,
			MessageID: t.messageID,
			Type:      "text",
			Text:      res.Response,
			Time:      &PartTime{Start: t.startedAtMs, End: now},
		}
		t.partsByID[txtID] = &part
		t.partOrder = append(t.partOrder, txtID)
		t.hasTextPart = true
		t.agyFinalResponseDone = true
		t.agyTrailingEmptyResponse = false
		evts = append(evts, SSEEvent{Type: "message.part.updated", Properties: map[string]interface{}{"part": part}})
	} else if !t.agyFinalResponseDone && strings.TrimSpace(res.Response) == "" && deniedNotice != "" {
		txtID := fmt.Sprintf("prt_%s_text_denied", t.messageID)
		part := MessagePart{
			ID:        txtID,
			SessionID: t.sessionID,
			MessageID: t.messageID,
			Type:      "text",
			Text:      deniedNotice,
			Time:      &PartTime{Start: t.startedAtMs, End: now},
		}
		t.partsByID[txtID] = &part
		t.partOrder = append(t.partOrder, txtID)
		evts = append(evts, SSEEvent{Type: "message.part.updated", Properties: map[string]interface{}{"part": part}})
	}

	if isErr {
		evts = append(evts, t.markAllAgyTextPartsTransitional()...)
		if strings.EqualFold(strings.TrimSpace(res.Error), "interrupted") {
			t.MsgInfo.Finish = "aborted"
			evts = append(evts,
				SSEEvent{Type: "message.updated", Properties: map[string]interface{}{"info": t.MsgInfo}},
				SSEEvent{Type: "session.status", Properties: map[string]interface{}{"sessionID": t.sessionID, "status": SessionStatus{Type: "idle"}}},
			)
			return evts
		}
		errMsg := strings.TrimSpace(res.Error)
		if errMsg == "" {
			errMsg = t.lastClaudeErrorText()
		}
		if errMsg == "" {
			errMsg = "Antigravity CLI execution error"
		}
		msgErr := NewAgyMessageError("RunnerError", errMsg)
		t.MsgInfo.Error = msgErr
		t.MsgInfo.Finish = "error"
		evts = append(evts,
			SSEEvent{Type: "message.updated", Properties: map[string]interface{}{"info": t.MsgInfo}},
			SSEEvent{Type: "session.error", Properties: map[string]interface{}{"sessionID": t.sessionID, "error": msgErr}},
			SSEEvent{Type: "session.status", Properties: map[string]interface{}{"sessionID": t.sessionID, "status": SessionStatus{Type: "idle"}}},
		)
		return evts
	}

	t.MsgInfo.Finish = "stop"
	evts = append(evts,
		SSEEvent{Type: "message.updated", Properties: map[string]interface{}{"info": t.MsgInfo}},
		SSEEvent{Type: "session.status", Properties: map[string]interface{}{"sessionID": t.sessionID, "status": SessionStatus{Type: "idle"}}},
		SSEEvent{Type: "session.idle", Properties: map[string]interface{}{"sessionID": t.sessionID}},
	)
	return evts
}

func (t *TurnTranslator) markEarlierAgyTextPartsTransitional(currentStep int) []SSEEvent {
	if currentStep <= 0 {
		return nil
	}
	var evts []SSEEvent
	for _, id := range t.partOrder {
		p := t.partsByID[id]
		if p == nil || p.Type != "text" {
			continue
		}
		step, ok := parseAgyPartStepIndex(p.ID)
		if !ok || step >= currentStep {
			continue
		}
		if markAgyTextPartTransitional(p) {
			evts = append(evts, SSEEvent{Type: "message.part.updated", Properties: map[string]interface{}{"part": clonePart(*p)}})
		}
	}
	return evts
}

func (t *TurnTranslator) markAllAgyTextPartsTransitional() []SSEEvent {
	var evts []SSEEvent
	for _, id := range t.partOrder {
		p := t.partsByID[id]
		if p == nil || p.Type != "text" {
			continue
		}
		if _, ok := parseAgyPartStepIndex(p.ID); !ok {
			continue
		}
		if markAgyTextPartTransitional(p) {
			evts = append(evts, SSEEvent{Type: "message.part.updated", Properties: map[string]interface{}{"part": clonePart(*p)}})
		}
	}
	return evts
}
