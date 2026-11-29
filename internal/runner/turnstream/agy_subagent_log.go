package turnstream

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const maxAgySubagentDrainChunks = 32

// agyInvokeSubagentOutputHasConvID reports whether an invoke_subagent tool
// result payload names targetConvID in either flat JSON or a subagents array.
func agyInvokeSubagentOutputHasConvID(raw, targetConvID string) bool {
	targetConvID = strings.TrimSpace(targetConvID)
	if targetConvID == "" {
		return false
	}
	text := stripAgyResultHeader(raw)
	for search := text; ; {
		idx := strings.IndexByte(search, '{')
		if idx < 0 {
			return false
		}
		search = search[idx:]
		var obj map[string]interface{}
		dec := json.NewDecoder(strings.NewReader(search))
		if err := dec.Decode(&obj); err == nil && obj != nil {
			if cid := strings.TrimSpace(firstString(obj["conversationId"], obj["conversation_id"])); cid == targetConvID {
				return true
			}
			if list, ok := obj["subagents"].([]interface{}); ok {
				for _, item := range list {
					if m, ok := item.(map[string]interface{}); ok {
						if cid := strings.TrimSpace(firstString(m["conversationId"], m["conversation_id"])); cid == targetConvID {
							return true
						}
					}
				}
			}
		}
		search = search[1:]
	}
}

// IsAgySubagentConversation verifies from the parent conversation's own
// Antigravity transcript that childConvID was returned by a planned
// invoke_subagent tool call in the active trajectory segment. Arbitrary tool
// outputs (such as read_file or run_command) are ignored so untrusted content
// cannot authorize an unrelated conversation.
func IsAgySubagentConversation(parentConvID, childConvID string) bool {
	parentConvID = strings.TrimSpace(parentConvID)
	childConvID = strings.TrimSpace(childConvID)
	if parentConvID == "" || childConvID == "" || parentConvID == childConvID {
		return false
	}
	if !validStoreID(parentConvID) || !validStoreID(childConvID) {
		return false
	}
	for _, root := range agyBrainRoots() {
		dir := agyTranscriptLogDir(root, parentConvID)
		for _, name := range []string{"transcript_full.jsonl", "transcript.jsonl"} {
			f, err := os.Open(filepath.Join(dir, name))
			if err != nil {
				continue
			}
			invokeSteps := make(map[int]bool)
			matched := false
			scanner := bufio.NewScanner(f)
			scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
			for scanner.Scan() {
				var row agyTranscriptRow
				if json.Unmarshal(bytes.TrimSpace(scanner.Bytes()), &row) != nil {
					continue
				}
				if row.StepIndex == 0 && row.Type == "USER_INPUT" {
					clear(invokeSteps)
					matched = false
				}
				switch row.Type {
				case "PLANNER_RESPONSE":
					for i, call := range row.ToolCalls {
						if strings.EqualFold(strings.TrimSpace(call.Name), "invoke_subagent") {
							invokeSteps[row.StepIndex+1+i] = true
						}
					}
				case "GENERIC":
					if invokeSteps[row.StepIndex] && agyInvokeSubagentOutputHasConvID(row.Content, childConvID) {
						matched = true
					}
				}
			}
			_ = f.Close()
			if matched {
				return true
			}
		}
	}
	return false
}

func (t *TurnTranslator) pollAgySubagent(tr *agySubagentTrack) []SSEEvent {
	evts, _ := t.pollAgySubagentOnce(tr)
	return evts
}

// drainAgySubagent reads all available complete transcript chunks up to a safe
// bound so settle/finish paths do not truncate transcripts larger than 1 MiB.
func (t *TurnTranslator) drainAgySubagent(tr *agySubagentTrack) []SSEEvent {
	var evts []SSEEvent
	for i := 0; i < maxAgySubagentDrainChunks; i++ {
		chunk, advanced := t.pollAgySubagentOnce(tr)
		evts = append(evts, chunk...)
		if !advanced {
			break
		}
	}
	return evts
}

func (t *TurnTranslator) pollAgySubagentOnce(tr *agySubagentTrack) ([]SSEEvent, bool) {
	if tr.logPath == "" {
		tr.logPath = resolveAgySubagentLog("", tr.conversationID)
	}
	if tr.logPath == "" {
		return nil, false
	}
	rows, modMs, ok := advanceAgySubagentLog(tr)
	if !ok {
		return nil, false
	}
	tr.lastActivityMs = max(tr.lastActivityMs, modMs)
	c := t.children[tr.partID]
	if c == nil {
		return nil, true
	}
	var evts []SSEEvent
	var parentTokensUpdated, childTokensUpdated bool
	for _, row := range rows {
		if row.StepIndex <= c.minStepIndex {
			continue
		}
		evts = append(evts, agyRowToChildEvents(c, row, modMs)...)
		if row.Type == "PLANNER_RESPONSE" {
			u := agyUsage{
				InputTokens:     row.InputTokens,
				OutputTokens:    row.OutputTokens,
				ThinkingTokens:  row.ThinkingTokens,
				CacheReadTokens: row.CacheReadTokens,
			}
			if c.noteAgyUsage(row.StepIndex, u) {
				childTokensUpdated = true
			}
			if t.noteAgyStepUsage(fmt.Sprintf("sub:%s:%d", tr.partID, row.StepIndex), u) {
				parentTokensUpdated = true
			}
		}
	}
	if childTokensUpdated {
		evts = append(evts, SSEEvent{Type: "message.updated", Properties: map[string]interface{}{"info": c.asst}})
	}
	if parentTokensUpdated {
		evts = append(evts, SSEEvent{Type: "message.updated", Properties: map[string]interface{}{"info": t.MsgInfo}})
	}
	return evts, true
}

// agyRowToChildEvents maps one subagent transcript row onto child parts:
// planner responses carry thinking, text and tool calls; GENERIC rows are
// the results of those calls, in order.
func agyRowToChildEvents(c *childSink, row agyTranscriptRow, fallbackMs int64) []SSEEvent {
	at := fallbackMs
	if ts, err := time.Parse(time.RFC3339, row.CreatedAt); err == nil {
		at = ts.UnixMilli()
	}
	var evts []SSEEvent
	switch row.Type {
	case "PLANNER_RESPONSE":
		evts = append(evts, c.upsertText("reasoning", fmt.Sprintf("reason_%d", row.StepIndex), row.Thinking, at, at)...)
		evts = append(evts, c.upsertText("text", fmt.Sprintf("text_%d", row.StepIndex), row.Content, at, at)...)
		for j, call := range row.ToolCalls {
			suffix := fmt.Sprintf("tool_%d_%d", row.StepIndex, j)
			evts = append(evts, c.startTool(suffix, "", call.Name, decodeAgyToolArgs(call.Args), at)...)
		}
	case "GENERIC":
		evts = append(evts, c.finishTool("", stripAgyResultHeader(row.Content), false, at)...)
	}
	return evts
}

func canFallbackSubagentSender(sender string) bool {
	s := strings.TrimSpace(sender)
	if s == "" {
		return true
	}
	if strings.EqualFold(s, "system") || strings.Contains(s, "/") {
		return false
	}
	return true
}

func unwrapAgySubagentIdleNotice(sender, body string) (string, string, bool) {
	if !strings.EqualFold(strings.TrimSpace(sender), "system") {
		return sender, body, false
	}
	const prefix = "Subagent "
	const idleMarker = " has gone idle."
	trimmed := strings.TrimSpace(body)
	if !strings.HasPrefix(trimmed, prefix) {
		return sender, body, false
	}
	rest := trimmed[len(prefix):]
	idx := strings.Index(rest, idleMarker)
	if idx <= 0 {
		return sender, body, false
	}
	convID := strings.TrimSpace(rest[:idx])
	if convID == "" || strings.ContainsAny(convID, " \t\r\n") {
		return sender, body, false
	}
	after := strings.TrimSpace(rest[idx+len(idleMarker):])
	const respMarker = "This was the subagent's most recent response:"
	if strings.HasPrefix(after, respMarker) {
		after = strings.TrimSpace(after[len(respMarker):])
	}
	return convID, after, true
}

// parseAgySystemMessageDetail extracts sender, body, and whether the message
// was unwrapped from an Antigravity "Subagent <id> has gone idle." notice.
func parseAgySystemMessageDetail(raw string) (sender, body string, isIdleNotice bool) {
	text := strings.TrimSpace(raw)
	if i := strings.Index(text, "<SYSTEM_MESSAGE>"); i >= 0 {
		text = text[i+len("<SYSTEM_MESSAGE>"):]
	}
	text = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(text), "</SYSTEM_MESSAGE>"))
	header := text
	if i := strings.Index(header, "content="); i >= 0 {
		header = header[:i]
		body = strings.TrimSpace(text[i+len("content="):])
	} else {
		body = text
	}
	for _, field := range strings.Fields(header) {
		if v, ok := strings.CutPrefix(field, "sender="); ok {
			sender = v
		}
	}
	return unwrapAgySubagentIdleNotice(sender, body)
}

// parseAgySystemMessage extracts sender and body from a transcript row such as
// "<SYSTEM_MESSAGE>\n[Message] timestamp=… sender=<conv> priority=… content=<text>".
func parseAgySystemMessage(raw string) (sender, body string) {
	sender, body, _ = parseAgySystemMessageDetail(raw)
	return sender, body
}
