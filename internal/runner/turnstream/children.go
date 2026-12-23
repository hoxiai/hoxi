package turnstream

import (
	"fmt"
	"strings"
)

// Subagents of a runner turn (agy `invoke_subagent`, Claude Code `Agent`)
// are surfaced as child Hoxi sessions whose ParentID is the running session.
// The parent's `task` part carries `metadata.sessionId`, so the existing
// subagent UI (inline step list, banner, Open button) renders them the same
// way it renders OpenCode child sessions.

// ChildSessionSpec describes a subagent conversation to create a session for.
type ChildSessionSpec struct {
	Title      string
	Prompt     string
	ProviderID string
	ModelID    string
	Mode       string
	Agent      string
	ExternalID string
}

// PriorSubagent describes an already-persisted child session from an earlier
// turn of the same parent session so cross-turn wake-ups (e.g. Antigravity
// send_message) can resume live transcript polling and busy tracking without
// creating a duplicate child session or duplicating earlier transcript steps.
type PriorSubagent struct {
	Info          SessionInfo
	LastStepIndex int // highest transcript step_index already persisted (-1 when none)
}

type childSink struct {
	info         SessionInfo
	asst         MessageInfo
	parts        map[string]*MessagePart
	pending      []string          // tool part IDs still waiting for a result, oldest first
	byCallID     map[string]string // runtime tool call ID -> part ID
	msgUsage     map[string]claudeUsage
	lastMsgKey   string
	agySteps     map[int]agyUsage
	minStepIndex int
	closed       bool
}

// openChild creates the child session for key once; it returns nil when the
// host provides no session factory (tests, or a failed store write).
func (t *TurnTranslator) openChild(key string, spec ChildSessionSpec, now int64) []SSEEvent {
	if t.CreateChild == nil || t.children[key] != nil {
		return nil
	}
	info, ok := t.CreateChild(spec)
	if !ok {
		return nil
	}
	suffix := fmt.Sprintf("%d_%d", now, len(t.childOrder))
	childMode := firstNonEmptyStr(spec.Mode, t.mode)
	childAgent := firstNonEmptyStr(spec.Agent, childMode)
	user := MessageInfo{
		ID:        "msg_u_" + suffix,
		SessionID: info.ID,
		Role:      "user",
		Time:      MessageTime{Created: now},
		Agent:     childAgent,
	}
	c := &childSink{
		info: info,
		asst: MessageInfo{
			ID:         "msg_a_" + suffix,
			SessionID:  info.ID,
			Role:       "assistant",
			ParentID:   user.ID,
			Time:       MessageTime{Created: now + 1},
			ModelID:    firstNonEmptyStr(info.ModelID, spec.ModelID, t.MsgInfo.ModelID),
			ProviderID: firstNonEmptyStr(info.ProviderID, spec.ProviderID, t.providerID),
			Mode:       childMode,
			Agent:      childAgent,
		},
		parts:        make(map[string]*MessagePart),
		byCallID:     make(map[string]string),
		msgUsage:     make(map[string]claudeUsage),
		agySteps:     make(map[int]agyUsage),
		minStepIndex: -1,
	}
	t.children[key] = c
	t.childOrder = append(t.childOrder, key)
	prompt := MessagePart{
		ID:        "prt_u_" + suffix,
		SessionID: info.ID,
		MessageID: user.ID,
		Type:      "text",
		Text:      firstNonEmptyStr(spec.Prompt, spec.Title),
	}
	return []SSEEvent{
		{Type: "session.created", Properties: map[string]interface{}{"info": info}},
		{Type: "session.status", Properties: map[string]interface{}{"sessionID": info.ID, "status": SessionStatus{Type: "busy"}}},
		{Type: "message.updated", Properties: map[string]interface{}{"info": user}},
		partUpdated(prompt),
		{Type: "message.updated", Properties: map[string]interface{}{"info": c.asst}},
	}
}

func (t *TurnTranslator) childSessionID(key string) string {
	if c := t.children[key]; c != nil {
		return c.info.ID
	}
	return ""
}

func (t *TurnTranslator) ChildSessionIDForKey(key string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.childSessionID(key)
}

func (t *TurnTranslator) OpenChildSession(key string, spec ChildSessionSpec, nowMs int64) ([]SSEEvent, string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.openChild(key, spec, nowMs), t.childSessionID(key)
}

func (t *TurnTranslator) UpsertChildText(key, partType, suffix, text string, startMs, endMs int64) ([]SSEEvent, string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var evts []SSEEvent
	if c := t.children[key]; c != nil {
		evts = c.upsertText(partType, suffix, text, startMs, endMs)
	}
	return evts, t.childSessionID(key)
}

func (t *TurnTranslator) DiscardChildPart(key, suffix string, endMs int64) ([]SSEEvent, string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var evts []SSEEvent
	if c := t.children[key]; c != nil {
		evts = c.discardPart(suffix, endMs)
	}
	return evts, t.childSessionID(key)
}

func (t *TurnTranslator) StartChildTool(key, toolKey, callID, toolName string, input, runMeta map[string]interface{}, nowMs int64) ([]SSEEvent, string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var evts []SSEEvent
	if c := t.children[key]; c != nil {
		started := c.startTool(toolKey, callID, toolName, input, nowMs)
		if len(started) > 0 {
			if len(runMeta) > 0 {
				if part := c.parts[c.byCallID[callID]]; part != nil && part.State != nil {
					part.State.Metadata = runMeta
					started = []SSEEvent{partUpdated(*part)}
				}
			}
			evts = append(evts, started...)
		} else if len(runMeta) > 0 {
			if part := c.parts[c.byCallID[callID]]; part != nil && part.State != nil {
				part.State.Metadata = runMeta
				evts = append(evts, partUpdated(*part))
			}
		}
	}
	return evts, t.childSessionID(key)
}

func (t *TurnTranslator) FinishChildTool(key, callID, output string, isError bool, step int, toolMeta map[string]interface{}, nowMs int64) ([]SSEEvent, string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var evts []SSEEvent
	if c := t.children[key]; c != nil {
		if part := c.parts[c.byCallID[callID]]; part != nil && part.State != nil {
			part.State.Metadata = toolMeta
			if step > 0 {
				part.Metadata = map[string]interface{}{"step": step}
			}
		}
		evts = c.finishTool(callID, output, isError, nowMs)
	}
	return evts, t.childSessionID(key)
}

func (t *TurnTranslator) CloseChildSession(key string, isError bool, nowMs int64) ([]SSEEvent, string) {
	return t.CloseChildSessionWithError(key, "", 0, isError, nowMs)
}

func (t *TurnTranslator) CloseChildSessionWithError(key, errMsg string, statusCode int, isError bool, nowMs int64) ([]SSEEvent, string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.closeChildWithError(key, errMsg, statusCode, isError, nowMs), t.childSessionID(key)
}

func (c *childSink) partID(suffix string) string {
	return "prt_" + c.asst.ID + "_" + suffix
}

func (c *childSink) noteClaudeUsage(msgID string, u *claudeUsage) bool {
	if c == nil || u == nil {
		return false
	}
	key := strings.TrimSpace(msgID)
	if key == "" {
		key = "_default"
	}
	c.msgUsage[key] = mergeClaudeUsage(c.msgUsage[key], u)
	c.lastMsgKey = key
	tokens := sumClaudeUsageMap(c.msgUsage)
	if tokens == nil {
		return false
	}
	if cu, ok := c.msgUsage[c.lastMsgKey]; ok {
		if ctx := cu.contextTokens(); ctx > 0 {
			tokens.Total = ctx
		}
	}
	if messageTokensEqual(c.asst.Tokens, tokens) {
		return false
	}
	c.asst.Tokens = tokens
	return true
}

func (c *childSink) noteAgyUsage(stepIndex int, u agyUsage) bool {
	if c == nil || u.empty() {
		return false
	}
	c.agySteps[stepIndex] = u
	var in, out, reasoning, cacheRead int
	latestStep := -1
	var latestUsage agyUsage
	for idx, s := range c.agySteps {
		in += max(0, s.InputTokens)
		out += s.normalizedOutputTokens()
		reasoning += max(0, s.ThinkingTokens)
		cacheRead += max(0, s.CacheReadTokens)
		if idx >= latestStep {
			latestStep = idx
			latestUsage = s
		}
	}
	total := latestUsage.contextTokens()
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
	if messageTokensEqual(c.asst.Tokens, tokens) {
		return false
	}
	c.asst.Tokens = tokens
	return true
}

// upsertText writes a whole text or reasoning part; subagent text arrives as
// complete blocks, never as deltas.
func (c *childSink) upsertText(kind, suffix, text string, start, end int64) []SSEEvent {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	id := c.partID(suffix)
	part := c.parts[id]
	if part == nil {
		part = &MessagePart{ID: id, SessionID: c.info.ID, MessageID: c.asst.ID, Type: kind}
		c.parts[id] = part
	}
	part.Text = text
	part.Time = &PartTime{Start: start, End: max(end, start)}
	return []SSEEvent{partUpdated(*part)}
}

func (c *childSink) discardPart(suffix string, end int64) []SSEEvent {
	id := c.partID(suffix)
	part := c.parts[id]
	if part == nil {
		return nil
	}
	start := end
	if part.Time != nil && part.Time.Start > 0 {
		start = part.Time.Start
	}
	part.Text = ""
	part.Time = &PartTime{Start: start, End: max(end, start)}
	if part.Metadata == nil {
		part.Metadata = map[string]interface{}{}
	}
	part.Metadata["discarded"] = true
	part.Metadata["signatureInvalidated"] = true
	delete(part.Metadata, "signature")
	delete(part.Metadata, "redactedData")
	return []SSEEvent{partUpdated(*part)}
}

func (c *childSink) startTool(suffix, callID, rawName string, params map[string]interface{}, start int64) []SSEEvent {
	id := c.partID(suffix)
	if c.parts[id] != nil {
		return nil
	}
	normTool, title, input := normalizeRunnerTool(rawName, params)
	part := &MessagePart{
		ID:        id,
		SessionID: c.info.ID,
		MessageID: c.asst.ID,
		Type:      "tool",
		Tool:      normTool,
		CallID:    firstNonEmptyStr(callID, id),
		State:     &ToolState{Status: "running", Input: input, Title: title, Time: &PartTime{Start: start}},
	}
	c.parts[id] = part
	c.pending = append(c.pending, id)
	if callID != "" {
		c.byCallID[callID] = id
	}
	return []SSEEvent{partUpdated(*part)}
}

// finishTool settles the tool part for callID, or the oldest open one when
// the runtime does not correlate results by ID.
func (c *childSink) finishTool(callID, output string, isError bool, end int64) []SSEEvent {
	id := c.byCallID[callID]
	if id == "" {
		if callID != "" || len(c.pending) == 0 {
			return nil
		}
		id = c.pending[0]
	}
	for i, p := range c.pending {
		if p == id {
			c.pending = append(c.pending[:i], c.pending[i+1:]...)
			break
		}
	}
	part := c.parts[id]
	if part == nil || part.State == nil {
		return nil
	}
	part.State.Status = "completed"
	part.State.Output = output
	if isError {
		part.State.Status = "error"
		part.State.Error = firstNonEmptyStr(output, "tool execution failed")
		part.State.Output = ""
	}
	part.State.Time = &PartTime{Start: part.State.Time.Start, End: max(end, part.State.Time.Start+1)}
	return []SSEEvent{partUpdated(*part)}
}

// closeChild finishes the subagent's assistant message and marks it idle.
func (t *TurnTranslator) closeChild(key string, failed bool, now int64) []SSEEvent {
	return t.closeChildWithError(key, "", 0, failed, now)
}

func (t *TurnTranslator) closeChildWithError(key, errMsg string, statusCode int, failed bool, now int64) []SSEEvent {
	c := t.children[key]
	if c == nil || c.closed {
		return nil
	}
	c.closed = true
	var evts []SSEEvent
	for len(c.pending) > 0 {
		evts = append(evts, c.finishTool("", "", failed, now)...)
	}
	c.asst.Time.Completed = now
	c.asst.Finish = "stop"
	if failed {
		c.asst.Finish = "aborted"
		if trimmed := strings.TrimSpace(errMsg); trimmed != "" {
			c.asst.Error = newClassifiedMessageError("SubagentError", trimmed, statusCode)
		}
	}
	return append(evts,
		SSEEvent{Type: "message.updated", Properties: map[string]interface{}{"info": c.asst}},
		SSEEvent{Type: "session.status", Properties: map[string]interface{}{"sessionID": c.info.ID, "status": SessionStatus{Type: "idle"}}},
	)
}

// reopenChild marks a previously closed child session busy again when the
// parent wakes it up with a follow-up message.
func (t *TurnTranslator) reopenChild(key string) []SSEEvent {
	c := t.children[key]
	if c == nil || !c.closed {
		return nil
	}
	c.closed = false
	c.asst.Time.Completed = 0
	c.asst.Finish = ""
	c.asst.Error = nil
	return []SSEEvent{
		{Type: "message.updated", Properties: map[string]interface{}{"info": c.asst}},
		{Type: "session.status", Properties: map[string]interface{}{"sessionID": c.info.ID, "status": SessionStatus{Type: "busy"}}},
	}
}

// reattachChild binds a persisted prior-turn child session onto the current
// translator so cross-turn send_message wake-ups resume live transcript
// polling and busy/idle status transitions without creating a duplicate child.
func (t *TurnTranslator) reattachChild(key string, prior PriorSubagent, prompt string, now int64) []SSEEvent {
	if strings.TrimSpace(prior.Info.ID) == "" || t.children[key] != nil {
		return nil
	}
	suffix := fmt.Sprintf("%d_%d", now, len(t.childOrder))
	childMode := firstNonEmptyStr(prior.Info.Mode, t.mode)
	user := MessageInfo{
		ID:        "msg_u_" + suffix,
		SessionID: prior.Info.ID,
		Role:      "user",
		Time:      MessageTime{Created: now},
		Agent:     childMode,
	}
	minStep := prior.LastStepIndex
	if minStep < -1 {
		minStep = -1
	}
	c := &childSink{
		info: prior.Info,
		asst: MessageInfo{
			ID:         "msg_a_" + suffix,
			SessionID:  prior.Info.ID,
			Role:       "assistant",
			ParentID:   user.ID,
			Time:       MessageTime{Created: now + 1},
			ModelID:    firstNonEmptyStr(prior.Info.ModelID, t.MsgInfo.ModelID),
			ProviderID: firstNonEmptyStr(prior.Info.ProviderID, t.providerID),
			Mode:       childMode,
			Agent:      childMode,
		},
		parts:        make(map[string]*MessagePart),
		byCallID:     make(map[string]string),
		msgUsage:     make(map[string]claudeUsage),
		agySteps:     make(map[int]agyUsage),
		minStepIndex: minStep,
	}
	t.children[key] = c
	t.childOrder = append(t.childOrder, key)
	evts := []SSEEvent{
		{Type: "session.status", Properties: map[string]interface{}{"sessionID": prior.Info.ID, "status": SessionStatus{Type: "busy"}}},
	}
	if trimmed := strings.TrimSpace(prompt); trimmed != "" {
		evts = append(evts,
			SSEEvent{Type: "message.updated", Properties: map[string]interface{}{"info": user}},
			partUpdated(MessagePart{
				ID:        "prt_u_" + suffix,
				SessionID: prior.Info.ID,
				MessageID: user.ID,
				Type:      "text",
				Text:      trimmed,
			}),
		)
	}
	evts = append(evts, SSEEvent{Type: "message.updated", Properties: map[string]interface{}{"info": c.asst}})
	return evts
}

// settleClosedChild finishes any tools appended to an already-closed child
// during a late transcript drain and advances its completion timestamp.
func (t *TurnTranslator) settleClosedChild(key string, failed bool, now int64) []SSEEvent {
	c := t.children[key]
	if c == nil {
		return nil
	}
	if !c.closed {
		return t.closeChild(key, failed, now)
	}
	var evts []SSEEvent
	for len(c.pending) > 0 {
		evts = append(evts, c.finishTool("", "", failed, now)...)
	}
	if now > c.asst.Time.Completed {
		c.asst.Time.Completed = now
		evts = append(evts, SSEEvent{Type: "message.updated", Properties: map[string]interface{}{"info": c.asst}})
	}
	return evts
}

func (t *TurnTranslator) closeAllChildren(failed bool, now int64) []SSEEvent {
	var evts []SSEEvent
	for _, key := range t.childOrder {
		evts = append(evts, t.closeChild(key, failed, now)...)
	}
	return evts
}

// ChildSessionIDs lists every child session this turn created.
func (t *TurnTranslator) ChildSessionIDs() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	ids := make([]string, 0, len(t.childOrder))
	for _, key := range t.childOrder {
		ids = append(ids, t.children[key].info.ID)
	}
	return ids
}

// LookupSubagentSessionID resolves the child Hoxi session ID that owns
// runtimeAgentID (e.g., Claude Code agent_id / Antigravity conversationId)
// or toolCallID (a subagent tool call already observed in this turn).
func (t *TurnTranslator) LookupSubagentSessionID(runtimeAgentID, toolCallID string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if aid := strings.TrimSpace(runtimeAgentID); aid != "" {
		if callKey := t.claudeTaskByAgent[aid]; callKey != "" {
			if id := t.childSessionID(callKey); id != "" {
				return id
			}
		}
		if tr := t.subagentByConv[aid]; tr != nil {
			if id := t.childSessionID(tr.partID); id != "" {
				return id
			}
		}
		for _, key := range t.childOrder {
			if c := t.children[key]; c != nil && strings.TrimSpace(c.info.ExternalID) == aid {
				return c.info.ID
			}
		}
	}
	if cid := strings.TrimSpace(toolCallID); cid != "" {
		for _, key := range t.childOrder {
			if c := t.children[key]; c != nil && c.byCallID[cid] != "" {
				return c.info.ID
			}
		}
	}
	return ""
}

// AbandonTurn settles subagents and background tasks when the CLI exits without a result event.
func (t *TurnTranslator) AbandonTurn(now int64) []SSEEvent {
	t.mu.Lock()
	defer t.mu.Unlock()
	evts := t.finishAgySubagents(true, now)
	evts = append(evts, t.finishAgyBackgroundTasks(true, now)...)
	evts = append(evts, t.finishClaudeSubagents(true, now)...)
	return append(evts, t.closeAllChildren(true, now)...)
}

// eventSessionID returns the session an event belongs to, so a turn's
// events can be routed to its child sessions.
func eventSessionID(evt SSEEvent) string {
	if sid, ok := evt.Properties["sessionID"].(string); ok && sid != "" {
		return sid
	}
	switch v := evt.Properties["info"].(type) {
	case MessageInfo:
		return v.SessionID
	case SessionInfo:
		return v.ID
	}
	if part, ok := evt.Properties["part"].(MessagePart); ok {
		return part.SessionID
	}
	return ""
}
