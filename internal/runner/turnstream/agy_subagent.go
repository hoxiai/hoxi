package turnstream

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Antigravity dispatches subagents asynchronously: the `subagent` step goes
// ACTIVE -> DONE within milliseconds, the subagents' own steps never reach
// stdout, and each report comes back later as a content-less `system_message`
// step whose text only exists in the parent's brain transcript.
//
// Each dispatched subagent gets its own `task` part and child session. The
// part is pending until the dispatch is DONE, running until the subagent's
// report arrives, then completed with the report as output. The child session
// is filled from the subagent's own transcript, which agy names in `log_uri`.

type agySubagentInfo struct {
	Subagents []agySubagentSpec `json:"subagents"`
}

type agySubagentSpec struct {
	TypeName       string `json:"type_name"`
	Role           string `json:"role"`
	Model          string `json:"model"`
	InitialPrompt  string `json:"initial_prompt"`
	ConversationID string `json:"conversation_id"`
	LogURI         string `json:"log_uri"`
}

type agySubagentTrack struct {
	partID         string
	stepIndex      int
	role           string
	typeName       string
	model          string
	prompt         string
	conversationID string
	logPath        string
	reported       bool
	lastActivityMs int64
	readOffset     int64
}

func isAgySubagentDispatch(su *agyStepUpdate) bool {
	if su.StepType == "subagent" {
		return true
	}
	name := su.ToolName
	if name == "" && su.ToolInfo != nil {
		name = su.ToolInfo.Name
	}
	return strings.EqualFold(strings.TrimSpace(name), "invoke_subagent")
}

func normalizeAgySubagentModel(raw string) string {
	m := strings.TrimSpace(raw)
	if strings.EqualFold(m, "inherit") {
		return ""
	}
	return m
}

func parseAgyInvokeSubagentOutput(raw string) (convID, logURI string) {
	text := stripAgyResultHeader(raw)
	for search := text; ; {
		idx := strings.IndexByte(search, '{')
		if idx < 0 {
			return "", ""
		}
		search = search[idx:]
		var obj map[string]interface{}
		dec := json.NewDecoder(strings.NewReader(search))
		if err := dec.Decode(&obj); err == nil && obj != nil {
			cid := strings.TrimSpace(firstString(obj["conversationId"], obj["conversation_id"]))
			uri := strings.TrimSpace(firstString(obj["logAbsoluteUri"], obj["log_uri"]))
			if cid != "" || uri != "" {
				return cid, uri
			}
		}
		search = search[1:]
	}
}

// agySubagentSpecs reads the dispatch payload from `subagent_info`, the batch
// `tool_info.parameters.Subagents` list, or Antigravity 2.0's flat single-call
// `invoke_subagent` tool parameters and JSON result block.
func (t *TurnTranslator) agySubagentSpecs(su *agyStepUpdate) []agySubagentSpec {
	if su.SubagentInfo != nil && len(su.SubagentInfo.Subagents) > 0 {
		return su.SubagentInfo.Subagents
	}
	if su.ToolInfo != nil {
		if list, ok := su.ToolInfo.Parameters["Subagents"].([]interface{}); ok && len(list) > 0 {
			specs := make([]agySubagentSpec, 0, len(list))
			for _, item := range list {
				m, ok := item.(map[string]interface{})
				if !ok {
					continue
				}
				specs = append(specs, agySubagentSpec{
					TypeName:       firstString(m["TypeName"], m["type_name"]),
					Role:           firstString(m["Role"], m["role"]),
					Model:          normalizeAgySubagentModel(firstString(m["Model"], m["model"])),
					InitialPrompt:  firstString(m["Prompt"], m["InitialPrompt"], m["initial_prompt"]),
					ConversationID: firstString(m["ConversationId"], m["conversation_id"]),
					LogURI:         firstString(m["LogAbsoluteUri"], m["logAbsoluteUri"], m["log_uri"]),
				})
			}
			return specs
		}
	}
	if !isAgySubagentDispatch(su) {
		return nil
	}
	var params map[string]interface{}
	var rawOut string
	if su.ToolInfo != nil {
		params = su.ToolInfo.Parameters
		rawOut = su.ToolInfo.Output
	}
	if firstString(params["Role"], params["role"], params["Prompt"], params["InitialPrompt"], params["initial_prompt"]) == "" && t.editPayloads != nil {
		if planned := t.editPayloads.lookupPlannedToolArgs(su.StepIndex, "invoke_subagent"); planned != nil {
			params = mergeAgyEditParams(params, planned)
		}
	}
	spec := agySubagentSpec{
		TypeName:       firstString(params["TypeName"], params["type_name"]),
		Role:           firstString(params["Role"], params["role"]),
		Model:          normalizeAgySubagentModel(firstString(params["Model"], params["model"])),
		InitialPrompt:  firstString(params["Prompt"], params["InitialPrompt"], params["initial_prompt"]),
		ConversationID: firstString(params["ConversationId"], params["conversation_id"]),
		LogURI:         firstString(params["LogAbsoluteUri"], params["logAbsoluteUri"], params["log_uri"]),
	}
	outConvID, outLogURI := parseAgyInvokeSubagentOutput(rawOut)
	if outConvID == "" && su.State == "DONE" && t.LookupStep != nil && t.externalID != "" {
		outConvID, outLogURI = parseAgyInvokeSubagentOutput(t.LookupStep(t.externalID, su.StepIndex))
	}
	spec.ConversationID = firstNonEmptyStr(spec.ConversationID, outConvID)
	spec.LogURI = firstNonEmptyStr(spec.LogURI, outLogURI)
	return []agySubagentSpec{spec}
}

func (t *TurnTranslator) handleAgySubagentStep(su *agyStepUpdate, now int64) []SSEEvent {
	var evts []SSEEvent
	startMs := t.stepStartMs[su.StepIndex]
	for i, spec := range t.agySubagentSpecs(su) {
		partID := fmt.Sprintf("prt_%s_tool_%d_%d", t.messageID, su.StepIndex, i)
		tr := t.subagentByPart[partID]
		if tr == nil {
			tr = &agySubagentTrack{partID: partID, stepIndex: su.StepIndex, lastActivityMs: now}
			t.subagentByPart[partID] = tr
			t.subagentOrder = append(t.subagentOrder, partID)
		} else if tr.stepIndex == 0 && su.StepIndex > 0 {
			tr.stepIndex = su.StepIndex
		}
		tr.role = firstNonEmptyStr(spec.Role, tr.role, spec.TypeName, "subagent")
		tr.typeName = firstNonEmptyStr(spec.TypeName, tr.typeName)
		tr.model = firstNonEmptyStr(spec.Model, tr.model)
		tr.prompt = firstNonEmptyStr(spec.InitialPrompt, tr.prompt)
		if cid := strings.TrimSpace(spec.ConversationID); cid != "" && tr.conversationID == "" {
			tr.conversationID = cid
			t.subagentByConv[cid] = tr
		}
		if tr.logPath == "" {
			tr.logPath = resolveAgySubagentLog(spec.LogURI, tr.conversationID)
		}

		part, exists := t.partsByID[partID]
		if !exists {
			part = &MessagePart{
				ID:        partID,
				SessionID: t.sessionID,
				MessageID: t.messageID,
				Type:      "tool",
				Tool:      "task",
				CallID:    fmt.Sprintf("call_%s_%d_%d", t.messageID, su.StepIndex, i),
				State:     &ToolState{Status: "pending", Time: &PartTime{Start: startMs}},
			}
			t.partsByID[partID] = part
			t.partOrder = append(t.partOrder, partID)
		}
		state := part.State
		state.Input = map[string]interface{}{
			"description":   tr.role,
			"subagent_type": firstNonEmptyStr(tr.typeName, "general"),
			"prompt":        tr.prompt,
		}
		if tr.model != "" {
			state.Input["model"] = tr.model
		}
		state.Title = tr.role
		switch {
		case tr.reported:
		case su.State == "ERROR" || (su.ToolInfo != nil && su.ToolInfo.Error != nil && strings.TrimSpace(su.ToolInfo.Error.Message) != ""):
			tr.reported = true
			state.Status = "error"
			state.Error = "subagent dispatch failed"
			if su.ToolInfo != nil && su.ToolInfo.Error != nil && strings.TrimSpace(su.ToolInfo.Error.Message) != "" {
				state.Error = strings.TrimSpace(su.ToolInfo.Error.Message)
			}
			state.Time = &PartTime{Start: startMs, End: now}
		case su.State == "DONE":
			state.Status = "running"
			evts = append(evts, t.openChild(partID, ChildSessionSpec{
				Title:      tr.role,
				Prompt:     tr.prompt,
				ModelID:    tr.model,
				Agent:      firstNonEmptyStr(tr.typeName, tr.role),
				ExternalID: tr.conversationID,
			}, now)...)
			if tr.conversationID != "" {
				t.bindChildExternalID(partID, tr.conversationID)
			}
		}
		t.refreshSubagentMeta(tr)
		evts = append(evts, partUpdated(*part))
	}
	return evts
}

func isAgyServerRestartNotice(sender, body string) bool {
	return strings.EqualFold(strings.TrimSpace(sender), "system") &&
		strings.Contains(body, "stopped due to server restart")
}

// handleAgySystemMessage attaches a subagent report to its task part.
func (t *TurnTranslator) handleAgySystemMessage(su *agyStepUpdate, now int64) []SSEEvent {
	var content string
	if t.LookupStep != nil && t.externalID != "" {
		content = t.LookupStep(t.externalID, su.StepIndex)
	}
	sender, body, isIdleNotice := parseAgySystemMessageDetail(content)
	if isAgyServerRestartNotice(sender, body) {
		return nil
	}
	t.agyFinalResponseDone = false
	t.agyFinalResponseStep = 0
	t.agyTrailingEmptyResponse = false
	if notice, ok := parseAgyBackgroundTaskNotification(sender, body); ok {
		return t.handleAgyBackgroundTaskNotice(su, sender, notice, now)
	}

	var tr *agySubagentTrack
	if sender != "" {
		tr = t.subagentByConv[sender]
		if tr == nil && canFallbackSubagentSender(sender) {
			t.backfillUnidentifiedSubagents()
			tr = t.subagentByConv[sender]
		}
		if tr == nil && canFallbackSubagentSender(sender) {
			if t.isKnownPriorSubagent(sender) {
				if isIdleNotice {
					return nil
				}
			} else {
				// Only bind an unrecognized sender to an unreported subagent whose
				// conversation ID is still unknown; never attribute sender X to a
				// subagent already known to belong to conversation Y or an earlier turn.
				tr = t.firstUnidentifiedUnreportedSubagent()
				if tr != nil {
					tr.conversationID = sender
					t.subagentByConv[sender] = tr
					if tr.logPath == "" {
						tr.logPath = resolveAgySubagentLog("", sender)
					}
					t.bindChildExternalID(tr.partID, sender)
				}
			}
		}
	} else {
		tr = t.firstUnreportedSubagent()
	}

	if tr != nil {
		var evts []SSEEvent
		if tr.reported {
			evts = t.handleFollowUpAgySubagentMessage(tr, body, isIdleNotice, now)
		} else {
			evts = t.settleAgySubagent(tr, body, false, now)
		}
		if t.partsByID[tr.partID] != nil || isIdleNotice || strings.TrimSpace(body) == "" {
			return evts
		}
		reportID := fmt.Sprintf("prt_%s_report_%d", t.messageID, su.StepIndex)
		meta := map[string]interface{}{
			"runner":    string(RuntimeAntigravity),
			"eventKind": "subagent_report",
			"sender":    sender,
		}
		if tr.role != "" {
			meta["subagentTitle"] = tr.role
		}
		if childID := t.childSessionID(tr.partID); childID != "" {
			meta["sessionId"] = childID
		}
		report := &MessagePart{
			ID:        reportID,
			SessionID: t.sessionID,
			MessageID: t.messageID,
			Type:      "tool",
			Tool:      "agent_report",
			CallID:    fmt.Sprintf("call_%s_%d", t.messageID, su.StepIndex),
			State: &ToolState{
				Status:   "completed",
				Title:    firstNonEmptyStr(tr.role, summarizeAgySystemMessageTitle(body)),
				Input:    map[string]interface{}{"sender": sender},
				Output:   body,
				Metadata: meta,
				Time:     &PartTime{Start: now, End: now + 1},
			},
		}
		if _, exists := t.partsByID[reportID]; !exists {
			t.partOrder = append(t.partOrder, reportID)
		}
		t.partsByID[reportID] = report
		return append(evts, partUpdated(*report))
	}
	if strings.TrimSpace(body) == "" {
		return nil
	}
	// Not a subagent report (or one we cannot attribute): keep it visible with
	// explicit event classification and summary instead of an opaque card.
	reportID := fmt.Sprintf("prt_%s_report_%d", t.messageID, su.StepIndex)
	eventKind := classifyAgySystemMessageEvent(sender, body, isIdleNotice)
	title := summarizeAgySystemMessageTitle(body)
	meta := map[string]interface{}{
		"runner":    string(RuntimeAntigravity),
		"eventKind": eventKind,
		"sender":    sender,
	}
	if sender != "" && canFallbackSubagentSender(sender) && t.LookupPriorSubagent != nil {
		if prior, ok := t.LookupPriorSubagent(sender); ok {
			meta["eventKind"] = "subagent_report"
			if prior.Info.ID != "" {
				meta["sessionId"] = prior.Info.ID
			}
			if strings.TrimSpace(prior.Info.Title) != "" {
				meta["subagentTitle"] = strings.TrimSpace(prior.Info.Title)
				title = strings.TrimSpace(prior.Info.Title)
			}
		}
	}
	report := &MessagePart{
		ID:        reportID,
		SessionID: t.sessionID,
		MessageID: t.messageID,
		Type:      "tool",
		Tool:      "agent_report",
		CallID:    fmt.Sprintf("call_%s_%d", t.messageID, su.StepIndex),
		State: &ToolState{
			Status:   "completed",
			Title:    title,
			Input:    map[string]interface{}{"sender": sender},
			Output:   body,
			Metadata: meta,
			Time:     &PartTime{Start: now, End: now + 1},
		},
	}
	if _, exists := t.partsByID[reportID]; !exists {
		t.partOrder = append(t.partOrder, reportID)
	}
	t.partsByID[reportID] = report
	return []SSEEvent{partUpdated(*report)}
}

// handleFollowUpAgySubagentMessage processes a subsequent message from a
// subagent that has already reported (for example, a trailing "has gone idle"
// notice right after send_message, or a second send_message after the parent
// woke the subagent up). It updates that same subagent and never steals another
// running subagent's task slot.
func (t *TurnTranslator) handleFollowUpAgySubagentMessage(tr *agySubagentTrack, body string, isIdleNotice bool, now int64) []SSEEvent {
	evts := t.drainAgySubagent(tr)
	if len(evts) > 0 {
		evts = append(evts, t.settleClosedChild(tr.partID, false, now)...)
	}
	tr.lastActivityMs = now
	if part := t.partsByID[tr.partID]; part != nil && part.State != nil {
		start := now
		if part.State.Time != nil && part.State.Time.Start > 0 {
			start = part.State.Time.Start
		}
		updated := false
		if !isIdleNotice {
			part.State.Status = "completed"
			part.State.Error = ""
			if strings.TrimSpace(body) != "" {
				part.State.Output = body
			}
			part.State.Time = &PartTime{Start: start, End: now}
			updated = true
		} else if strings.TrimSpace(part.State.Output) == "" && strings.TrimSpace(body) != "" {
			part.State.Output = body
			part.State.Time = &PartTime{Start: start, End: now}
			updated = true
		}
		if updated || len(evts) > 0 {
			t.refreshSubagentMeta(tr)
			evts = append(evts, partUpdated(*part))
		}
	}
	return evts
}

func (t *TurnTranslator) isKnownPriorSubagent(externalID string) bool {
	if t.IsKnownPriorSubagent != nil && t.IsKnownPriorSubagent(externalID) {
		return true
	}
	if t.LookupPriorSubagent != nil {
		_, ok := t.LookupPriorSubagent(externalID)
		return ok
	}
	return false
}

// reactivateAgySubagent marks an already-reported subagent (from this turn or a
// persisted prior turn) running again when the parent wakes it up via
// send_message, resuming live transcript polling and busy tracking.
func (t *TurnTranslator) reactivateAgySubagent(convID, prompt string, now int64) []SSEEvent {
	convID = strings.TrimSpace(convID)
	if convID == "" {
		return nil
	}
	tr := t.subagentByConv[convID]
	if tr == nil {
		t.backfillUnidentifiedSubagents()
		tr = t.subagentByConv[convID]
	}
	if tr == nil && t.LookupPriorSubagent != nil {
		if prior, ok := t.LookupPriorSubagent(convID); ok && strings.TrimSpace(prior.Info.ID) != "" {
			partKey := "prior_" + prior.Info.ID
			tr = &agySubagentTrack{
				partID:         partKey,
				role:           firstNonEmptyStr(prior.Info.Title, "subagent"),
				conversationID: convID,
				logPath:        resolveAgySubagentLog("", convID),
				lastActivityMs: now,
			}
			t.subagentByPart[partKey] = tr
			t.subagentByConv[convID] = tr
			t.subagentOrder = append(t.subagentOrder, partKey)
			return t.reattachChild(partKey, prior, prompt, now)
		}
	}
	if tr == nil || !tr.reported {
		return nil
	}
	tr.reported = false
	tr.lastActivityMs = now
	evts := t.reopenChild(tr.partID)
	if part := t.partsByID[tr.partID]; part != nil && part.State != nil {
		part.State.Status = "running"
		part.State.Error = ""
		start := now
		if part.State.Time != nil && part.State.Time.Start > 0 {
			start = part.State.Time.Start
		}
		part.State.Time = &PartTime{Start: start}
		t.refreshSubagentMeta(tr)
		evts = append(evts, partUpdated(*part))
	}
	return evts
}

func agyParamStringSlice(vals ...interface{}) []string {
	var out []string
	for _, v := range vals {
		switch items := v.(type) {
		case []string:
			for _, s := range items {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					out = append(out, trimmed)
				}
			}
		case []interface{}:
			for _, item := range items {
				if s, ok := item.(string); ok {
					if trimmed := strings.TrimSpace(s); trimmed != "" {
						out = append(out, trimmed)
					}
				}
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return nil
}

// handleAgySubagentControlTool mirrors parent send_message / manage_subagents
// lifecycle transitions onto the corresponding subagent task parts and children.
func (t *TurnTranslator) handleAgySubagentControlTool(rawName string, params map[string]interface{}, now int64) []SSEEvent {
	switch strings.ToLower(strings.TrimSpace(rawName)) {
	case "send_message":
		recipient := strings.TrimSpace(firstString(params["Recipient"], params["recipient"]))
		message := strings.TrimSpace(firstString(params["Message"], params["message"], params["Content"], params["content"]))
		return t.reactivateAgySubagent(recipient, message, now)
	case "manage_subagents":
		act := strings.ToLower(strings.TrimSpace(firstString(params["Action"], params["action"])))
		switch act {
		case "kill":
			ids := agyParamStringSlice(params["ConversationIds"], params["conversationIds"], params["conversation_ids"])
			if len(ids) == 0 {
				return nil
			}
			t.backfillUnidentifiedSubagents()
			var evts []SSEEvent
			for _, cid := range ids {
				tr := t.subagentByConv[cid]
				if tr == nil {
					continue
				}
				if !tr.reported {
					evts = append(evts, t.settleAgySubagentKilled(tr, now)...)
				} else if drained := t.drainAgySubagent(tr); len(drained) > 0 {
					evts = append(evts, drained...)
					evts = append(evts, t.settleClosedChild(tr.partID, false, now)...)
				}
			}
			return evts
		case "kill_all":
			var evts []SSEEvent
			for _, partID := range t.subagentOrder {
				tr := t.subagentByPart[partID]
				if tr == nil {
					continue
				}
				if !tr.reported {
					evts = append(evts, t.settleAgySubagentKilled(tr, now)...)
				} else if drained := t.drainAgySubagent(tr); len(drained) > 0 {
					evts = append(evts, drained...)
					evts = append(evts, t.settleClosedChild(tr.partID, false, now)...)
				}
			}
			return evts
		}
	}
	return nil
}

// settleAgySubagentKilled settles a still-running subagent terminated via
// manage_subagents(kill/kill_all) as aborted/cancelled rather than completed.
func (t *TurnTranslator) settleAgySubagentKilled(tr *agySubagentTrack, now int64) []SSEEvent {
	evts := t.drainAgySubagent(tr)
	tr.reported = true
	tr.lastActivityMs = now
	if part := t.partsByID[tr.partID]; part != nil && part.State != nil {
		part.State.Status = "error"
		part.State.Error = StoppedSubagentError
		part.State.Output = ""
		start := now
		if part.State.Time != nil && part.State.Time.Start > 0 {
			start = part.State.Time.Start
		}
		part.State.Time = &PartTime{Start: start, End: now}
		t.refreshSubagentMeta(tr)
		if part.State.Metadata == nil {
			part.State.Metadata = map[string]interface{}{}
		}
		part.State.Metadata["killed"] = true
		part.State.Metadata["outcome"] = "cancelled"
		evts = append(evts, partUpdated(*part))
	}
	return append(evts, t.closeChild(tr.partID, true, now)...)
}

// settleAgySubagent drains the subagent's transcript one last time, completes
// its task part (with the report, when known) and closes its child session.
func (t *TurnTranslator) settleAgySubagent(tr *agySubagentTrack, report string, failed bool, now int64) []SSEEvent {
	evts := t.drainAgySubagent(tr)
	tr.reported = true
	tr.lastActivityMs = now
	if part := t.partsByID[tr.partID]; part != nil && part.State != nil {
		if failed {
			part.State.Status = "error"
			part.State.Error = "turn ended before the subagent reported"
		} else {
			part.State.Status = "completed"
			if report != "" || part.State.Output == "" {
				part.State.Output = report
			}
		}
		start := now
		if part.State.Time != nil && part.State.Time.Start > 0 {
			start = part.State.Time.Start
		}
		part.State.Time = &PartTime{Start: start, End: now}
		t.refreshSubagentMeta(tr)
		evts = append(evts, partUpdated(*part))
	}
	return append(evts, t.closeChild(tr.partID, failed, now)...)
}

// finishAgySubagents settles subagents that are still out when the turn ends
// and picks up rows reported subagents wrote after their report.
func (t *TurnTranslator) finishAgySubagents(failed bool, now int64) []SSEEvent {
	var evts []SSEEvent
	for _, partID := range t.subagentOrder {
		if tr := t.subagentByPart[partID]; !tr.reported {
			evts = append(evts, t.settleAgySubagent(tr, "", failed, now)...)
		} else if drained := t.drainAgySubagent(tr); len(drained) > 0 {
			evts = append(evts, drained...)
			evts = append(evts, t.settleClosedChild(tr.partID, failed, now)...)
		}
	}
	return evts
}

func (t *TurnTranslator) refreshSubagentMeta(tr *agySubagentTrack) {
	part := t.partsByID[tr.partID]
	if part == nil || part.State == nil {
		return
	}
	meta := map[string]interface{}{
		"runner":         string(RuntimeAntigravity),
		"lastActivityAt": max(tr.lastActivityMs, t.lastActivityMs),
	}
	if id := t.childSessionID(tr.partID); id != "" {
		meta["sessionId"] = id
	}
	part.State.Metadata = meta
}

func (t *TurnTranslator) firstUnreportedSubagent() *agySubagentTrack {
	for _, partID := range t.subagentOrder {
		if tr := t.subagentByPart[partID]; !tr.reported {
			return tr
		}
	}
	return nil
}

func (t *TurnTranslator) firstUnidentifiedUnreportedSubagent() *agySubagentTrack {
	for _, partID := range t.subagentOrder {
		if tr := t.subagentByPart[partID]; tr != nil && !tr.reported && tr.conversationID == "" {
			return tr
		}
	}
	return nil
}

func (t *TurnTranslator) backfillUnidentifiedSubagents() {
	for _, partID := range t.subagentOrder {
		if tr := t.subagentByPart[partID]; tr != nil && tr.conversationID == "" {
			t.backfillAgySubagentIdentity(tr)
		}
	}
}

func (t *TurnTranslator) hasWaitingSubagents() bool {
	return t.firstUnreportedSubagent() != nil
}

// noteSubagentStep covers subagent steps leaking onto stdout under their own
// conversation ID: they count as subagent activity instead of becoming parts.
func (t *TurnTranslator) noteSubagentStep(su *agyStepUpdate, now int64) []SSEEvent {
	tr := t.subagentByConv[su.ConversationID]
	if tr == nil || tr.reported {
		return nil
	}
	tr.lastActivityMs = now
	var evts []SSEEvent
	if part := t.partsByID[tr.partID]; part != nil {
		t.refreshSubagentMeta(tr)
		evts = append(evts, partUpdated(*part))
	}
	if su.State == "DONE" && su.Usage != nil {
		if c := t.children[tr.partID]; c != nil && c.noteAgyUsage(su.StepIndex, *su.Usage) {
			evts = append(evts, SSEEvent{Type: "message.updated", Properties: map[string]interface{}{"info": c.asst}})
		}
		if t.noteAgyStepUsage(fmt.Sprintf("sub:%s:%d", tr.partID, su.StepIndex), *su.Usage) {
			evts = append(evts, SSEEvent{Type: "message.updated", Properties: map[string]interface{}{"info": t.MsgInfo}})
		}
	}
	return evts
}

// PollSubagentActivity mirrors what running subagents appended to their brain
// transcripts into their child sessions. It only touches files while
// subagents are outstanding and emits nothing when they did not move.
func (t *TurnTranslator) PollSubagentActivity() []SSEEvent {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.turnFinished {
		return nil
	}
	var evts []SSEEvent
	for _, partID := range t.subagentOrder {
		tr := t.subagentByPart[partID]
		if tr.reported {
			continue
		}
		t.backfillAgySubagentIdentity(tr)
		if childEvts := t.pollAgySubagent(tr); len(childEvts) > 0 {
			evts = append(evts, childEvts...)
			if part := t.partsByID[partID]; part != nil {
				t.refreshSubagentMeta(tr)
				evts = append(evts, partUpdated(*part))
			}
		}
	}
	return evts
}

func (t *TurnTranslator) bindChildExternalID(partID, convID string) {
	convID = strings.TrimSpace(convID)
	if convID == "" {
		return
	}
	c := t.children[partID]
	if c == nil || c.info.ExternalID == convID {
		return
	}
	c.info.ExternalID = convID
	if t.UpdateChildExternalID != nil && c.info.ID != "" {
		t.UpdateChildExternalID(c.info.ID, convID)
	}
}

func (t *TurnTranslator) backfillAgySubagentIdentity(tr *agySubagentTrack) {
	if tr == nil || tr.conversationID != "" || tr.stepIndex <= 0 || t.LookupStep == nil || t.externalID == "" {
		return
	}
	outConvID, outLogURI := parseAgyInvokeSubagentOutput(t.LookupStep(t.externalID, tr.stepIndex))
	if outConvID == "" {
		return
	}
	tr.conversationID = outConvID
	t.subagentByConv[outConvID] = tr
	if tr.logPath == "" {
		tr.logPath = resolveAgySubagentLog(outLogURI, tr.conversationID)
	}
	t.bindChildExternalID(tr.partID, outConvID)
}

func partUpdated(p MessagePart) SSEEvent {
	return SSEEvent{Type: "message.part.updated", Properties: map[string]interface{}{"part": clonePart(p)}}
}
