package turnstream

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// agyBackgroundTaskTrack correlates an Antigravity tool call that transitioned
// to an asynchronous background task (`<conv>/task-<N>`) with its eventual
// `system_message` completion receipt so the original tool card updates in
// place instead of spawning a disconnected `agent_report` row.
type agyBackgroundTaskTrack struct {
	taskID    string
	partID    string
	stepIndex int
	tool      string
	startMs   int64
	daemon    bool
	settled   bool
}

type agyBgTaskNotice struct {
	TaskID       string
	StillRunning bool
	Failed       bool
	ExitCode     int
	HasExitCode  bool
	DurationMs   int64
	CleanOutput  string
}

func isAgyBackgroundMergeableTool(normTool string) bool {
	switch strings.ToLower(strings.TrimSpace(normTool)) {
	case "bash", "run_workflow":
		return true
	default:
		return false
	}
}

func isAgyDaemonParam(params map[string]interface{}) bool {
	if params == nil {
		return false
	}
	for _, key := range []string{"IsDaemon", "isDaemon", "is_daemon"} {
		switch v := params[key].(type) {
		case bool:
			if v {
				return true
			}
		case string:
			if strings.EqualFold(strings.TrimSpace(v), "true") {
				return true
			}
		}
	}
	return false
}

// parseAgyBackgroundLaunchOutput detects Antigravity's asynchronous task
// handoff banner ("Tool is running as a background task with task id: <id>")
// strictly on the first non-empty line after any Created/Completed header so
// arbitrary command stdout cannot spoof a background task launch.
func parseAgyBackgroundLaunchOutput(raw string) (taskID, logOutput string, ok bool) {
	text := stripAgyResultHeader(raw)
	if text == "" {
		return "", "", false
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	firstIdx := -1
	for i, line := range lines {
		if strings.TrimSpace(line) != "" {
			firstIdx = i
			break
		}
	}
	if firstIdx < 0 {
		return "", "", false
	}
	firstLine := strings.TrimSpace(lines[firstIdx])
	lowerFirst := strings.ToLower(firstLine)
	prefixes := []string{
		"tool is running as a background task with task id:",
		"command is running as a background task with task id:",
	}
	matchedPrefix := ""
	for _, prefix := range prefixes {
		if strings.HasPrefix(lowerFirst, prefix) {
			matchedPrefix = prefix
			break
		}
	}
	if matchedPrefix == "" {
		return "", "", false
	}
	rest := strings.TrimSpace(firstLine[len(matchedPrefix):])
	if fields := strings.Fields(rest); len(fields) > 0 {
		taskID = strings.Trim(fields[0], `"'.,;`)
	}
	if taskID == "" {
		return "", "", false
	}

	var logLines []string
	inLogOutput := false
	for _, line := range lines[firstIdx+1:] {
		trimmed := strings.TrimSpace(line)
		if !inLogOutput {
			if trimmed == "" || strings.HasPrefix(strings.ToLower(trimmed), "task logs are available at:") {
				continue
			}
			if strings.EqualFold(trimmed, "log output:") {
				inLogOutput = true
				continue
			}
			if strings.HasPrefix(strings.ToLower(trimmed), "log output:") {
				inLogOutput = true
				if after := strings.TrimSpace(trimmed[len("log output:"):]); after != "" {
					logLines = append(logLines, after)
				}
				continue
			}
			continue
		}
		logLines = append(logLines, line)
	}
	return taskID, strings.TrimSpace(strings.Join(logLines, "\n")), true
}

// stripAgyTruncationPreamble drops Antigravity's outer truncation notice lines
// ("The tool's output was truncated due to being too long..." / "Here is a
// preview with the middle of the output truncated:") when they appear before
// the Duration/exit-code status header.
func stripAgyTruncationPreamble(lines []string) []string {
	rest := lines
	for len(rest) > 0 {
		trimmed := strings.TrimSpace(rest[0])
		lower := strings.ToLower(trimmed)
		if trimmed == "" ||
			strings.HasPrefix(lower, "the tool's output was truncated") ||
			strings.HasPrefix(lower, "here is a preview with the middle of the output truncated") {
			rest = rest[1:]
			continue
		}
		break
	}
	return rest
}

// parseAgyCommandExitCode extracts the integer exit code from Antigravity's
// leading "Command exited with code <N>." status line (stopping before any
// "Command output:" section so user stdout cannot spoof an exit status).
func parseAgyCommandExitCode(raw string) (int, bool) {
	text := stripAgyResultHeader(raw)
	if text == "" {
		return 0, false
	}
	lines := stripAgyTruncationPreamble(strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n"))
	checked := 0
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.EqualFold(trimmed, "command output:") {
			return 0, false
		}
		if code, ok := parseCommandExitedLine(trimmed); ok {
			return code, true
		}
		checked++
		if checked >= 6 {
			break
		}
	}
	return 0, false
}

func parseCommandExitedLine(trimmed string) (int, bool) {
	const prefix = "command exited with code "
	lower := strings.ToLower(trimmed)
	if !strings.HasPrefix(lower, prefix) {
		return 0, false
	}
	numStr := strings.TrimSuffix(strings.TrimSpace(trimmed[len(prefix):]), ".")
	if numStr == "" {
		return 0, false
	}
	code, err := strconv.Atoi(numStr)
	if err != nil {
		return 0, false
	}
	return code, true
}

func isAgyBackgroundTaskSender(sender string) bool {
	s := strings.TrimSpace(sender)
	idx := strings.LastIndex(s, "/task-")
	if idx <= 0 {
		return false
	}
	numPart := s[idx+len("/task-"):]
	if numPart == "" {
		return false
	}
	for i := 0; i < len(numPart); i++ {
		if numPart[i] < '0' || numPart[i] > '9' {
			return false
		}
	}
	return true
}

func parseAgyTaskIDFromHeaderLine(firstLine string) (taskID string, ok bool) {
	trimmed := strings.TrimSpace(firstLine)
	lower := strings.ToLower(trimmed)
	if !strings.HasPrefix(lower, "task id ") {
		return "", false
	}
	rest := strings.TrimSpace(trimmed[len("task id "):])
	if rest == "" {
		return "", false
	}
	if rest[0] == '"' || rest[0] == '\'' {
		quote := rest[0]
		end := strings.IndexByte(rest[1:], quote)
		if end <= 0 {
			return "", false
		}
		return strings.TrimSpace(rest[1 : 1+end]), true
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return "", false
	}
	return strings.Trim(fields[0], `"'.,;:`), true
}

func parseAgyBackgroundTaskNotification(sender, body string) (agyBgTaskNotice, bool) {
	trimmedBody := strings.TrimSpace(strings.ReplaceAll(body, "\r\n", "\n"))
	lines := strings.Split(trimmedBody, "\n")
	var firstLine string
	if len(lines) > 0 {
		firstLine = strings.TrimSpace(lines[0])
	}
	headerTaskID, hasHeader := parseAgyTaskIDFromHeaderLine(firstLine)
	senderIsTask := isAgyBackgroundTaskSender(sender)
	if !hasHeader && !senderIsTask {
		return agyBgTaskNotice{}, false
	}

	notice := agyBgTaskNotice{
		TaskID: firstNonEmptyStr(headerTaskID, strings.TrimSpace(sender)),
	}
	restLines := lines
	if hasHeader {
		lowerFirst := strings.ToLower(firstLine)
		if strings.Contains(lowerFirst, "still running") {
			notice.StillRunning = true
		}
		if strings.Contains(lowerFirst, "failed") || strings.Contains(lowerFirst, "timed out") || strings.Contains(lowerFirst, "error") {
			notice.Failed = true
		}
		restLines = lines[1:]
	}

	// Trim leading blank lines, truncation preamble, and optional "Duration: ..." line.
	restLines = stripAgyTruncationPreamble(restLines)
	if len(restLines) > 0 {
		if durStr, ok := cutPrefixFold(strings.TrimSpace(restLines[0]), "Duration:"); ok {
			if d, err := time.ParseDuration(strings.TrimSpace(durStr)); err == nil && d > 0 {
				notice.DurationMs = d.Milliseconds()
			}
			restLines = restLines[1:]
		}
	}

	// Drop trailing internal brain log URI lines ("Log: file:///...").
	for len(restLines) > 0 {
		last := strings.TrimSpace(restLines[len(restLines)-1])
		if last == "" || strings.HasPrefix(strings.ToLower(last), "log: file://") {
			restLines = restLines[:len(restLines)-1]
			continue
		}
		break
	}
	for len(restLines) > 0 && strings.TrimSpace(restLines[0]) == "" {
		restLines = restLines[1:]
	}

	// Inspect leading status line (before Command output:) for exit code.
	exitLineIdx := -1
	cmdOutputIdx := -1
	nonEmptySeen := 0
	for i, line := range restLines {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		if strings.EqualFold(t, "command output:") {
			cmdOutputIdx = i
			break
		}
		if exitLineIdx < 0 && nonEmptySeen < 6 {
			if code, ok := parseCommandExitedLine(t); ok {
				notice.ExitCode = code
				notice.HasExitCode = true
				if code != 0 {
					notice.Failed = true
				}
				exitLineIdx = i
			}
		}
		nonEmptySeen++
	}

	if notice.HasExitCode && notice.ExitCode == 0 && cmdOutputIdx >= 0 {
		// Check whether there are any extra informative lines between exitLineIdx and cmdOutputIdx.
		hasMidText := false
		for i := 0; i < cmdOutputIdx; i++ {
			if i == exitLineIdx {
				continue
			}
			if strings.TrimSpace(restLines[i]) != "" {
				hasMidText = true
				break
			}
		}
		afterOutput := strings.TrimSpace(strings.Join(restLines[cmdOutputIdx+1:], "\n"))
		if !hasMidText && afterOutput != "" {
			notice.CleanOutput = afterOutput
			return notice, true
		}
	}

	clean := strings.TrimSpace(strings.Join(restLines, "\n"))
	if clean == "" {
		clean = trimmedBody
	}
	notice.CleanOutput = clean
	return notice, true
}

func cutPrefixFold(s, prefix string) (string, bool) {
	if len(s) < len(prefix) {
		return "", false
	}
	if !strings.EqualFold(s[:len(prefix)], prefix) {
		return "", false
	}
	return s[len(prefix):], true
}

func shortAgyTaskLabel(taskID string) string {
	trimmed := strings.TrimSpace(taskID)
	if idx := strings.LastIndexByte(trimmed, '/'); idx >= 0 && idx+1 < len(trimmed) {
		return trimmed[idx+1:]
	}
	return trimmed
}

func cloneMetadata(m map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(m)+4)
	for k, v := range m {
		out[k] = v
	}
	return out
}

// applyAgyToolDoneLifecycle inspects a completed Antigravity tool step for
// background handoff ("Tool is running as a background task...") or exit-code
// metadata, transitioning non-daemon backgrounded commands/workflows back to
// running until their completion system_message arrives.
func (t *TurnTranslator) applyAgyToolDoneLifecycle(part *MessagePart, normTool string, rawParams map[string]interface{}, output string, stepIndex int, startMs int64) {
	if part == nil || part.State == nil {
		return
	}
	if isAgyBackgroundMergeableTool(normTool) {
		if taskID, logOutput, isBg := parseAgyBackgroundLaunchOutput(output); isBg {
			daemon := isAgyDaemonParam(rawParams)
			if t.agyBgTasks == nil {
				t.agyBgTasks = make(map[string]*agyBackgroundTaskTrack)
			}
			if _, exists := t.agyBgTasks[taskID]; !exists {
				t.agyBgTaskOrder = append(t.agyBgTaskOrder, taskID)
			}
			t.agyBgTasks[taskID] = &agyBackgroundTaskTrack{
				taskID:    taskID,
				partID:    part.ID,
				stepIndex: stepIndex,
				tool:      normTool,
				startMs:   startMs,
				daemon:    daemon,
			}
			meta := cloneMetadata(part.State.Metadata)
			meta["background"] = true
			meta["taskId"] = taskID
			if daemon {
				meta["daemon"] = true
				part.State.Status = "completed"
				part.State.Output = logOutput
			} else {
				part.State.Status = "running"
				part.State.Time = &PartTime{Start: startMs}
				part.State.Output = ""
				if logOutput != "" {
					meta["output"] = logOutput
				}
			}
			part.State.Metadata = meta
			return
		}
	}
	if normTool == "bash" {
		if code, ok := parseAgyCommandExitCode(output); ok {
			meta := cloneMetadata(part.State.Metadata)
			meta["exitCode"] = code
			part.State.Metadata = meta
		}
	}
}

// lookupAgyBackgroundTask resolves taskID to a current-turn tracked tool part.
// If stdout omitted tool_info.output on DONE, it verifies the exact taskID
// against that step's stored or transcript output before binding.
func (t *TurnTranslator) lookupAgyBackgroundTask(taskID string) *agyBackgroundTaskTrack {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil
	}
	if tr := t.agyBgTasks[taskID]; tr != nil {
		return tr
	}
	idx := strings.LastIndex(taskID, "/task-")
	if idx <= 0 {
		return nil
	}
	convPrefix := taskID[:idx]
	if t.externalID != "" && convPrefix != t.externalID {
		return nil
	}
	stepIdx, err := strconv.Atoi(taskID[idx+len("/task-"):])
	if err != nil || stepIdx <= 0 {
		return nil
	}
	partID := fmt.Sprintf("prt_%s_tool_%d", t.messageID, stepIdx)
	part := t.partsByID[partID]
	if part == nil || part.State == nil || !isAgyBackgroundMergeableTool(part.Tool) {
		return nil
	}
	verified := false
	if parsedID, _, ok := parseAgyBackgroundLaunchOutput(part.State.Output); ok && parsedID == taskID {
		verified = true
	} else if t.LookupStep != nil && t.externalID != "" {
		if parsedID, _, ok := parseAgyBackgroundLaunchOutput(t.LookupStep(t.externalID, stepIdx)); ok && parsedID == taskID {
			verified = true
		}
	}
	if !verified {
		return nil
	}
	startMs := t.stepStartMs[stepIdx]
	if part.State.Time != nil && part.State.Time.Start > 0 {
		startMs = part.State.Time.Start
	}
	track := &agyBackgroundTaskTrack{
		taskID:    taskID,
		partID:    partID,
		stepIndex: stepIdx,
		tool:      part.Tool,
		startMs:   startMs,
	}
	if t.agyBgTasks == nil {
		t.agyBgTasks = make(map[string]*agyBackgroundTaskTrack)
	}
	t.agyBgTasks[taskID] = track
	t.agyBgTaskOrder = append(t.agyBgTaskOrder, taskID)
	return track
}

func (t *TurnTranslator) handleAgyBackgroundTaskNotice(su *agyStepUpdate, sender string, notice agyBgTaskNotice, now int64) []SSEEvent {
	if bg := t.lookupAgyBackgroundTask(notice.TaskID); bg != nil {
		// Replayed progress cannot reopen a finished task. A daemon's
		// launch completes its card, but the task can still report an exit.
		if notice.StillRunning && bg.settled {
			return nil
		}
		if part := t.partsByID[bg.partID]; part != nil && part.State != nil {
			meta := cloneMetadata(part.State.Metadata)
			meta["background"] = true
			meta["taskId"] = notice.TaskID
			if notice.StillRunning {
				meta["lastActivityAt"] = now
				if notice.CleanOutput != "" {
					meta["output"] = notice.CleanOutput
				}
				if !bg.daemon {
					start := bg.startMs
					if start <= 0 && part.State.Time != nil && part.State.Time.Start > 0 {
						start = part.State.Time.Start
					}
					if start <= 0 {
						start = now
					}
					part.State.Status = "running"
					part.State.Time = &PartTime{Start: start}
				}
				part.State.Metadata = meta
				return []SSEEvent{partUpdated(*part)}
			}
			bg.settled = true
			delete(meta, "output")
			delete(meta, "backgroundRunning")
			start := bg.startMs
			if start <= 0 && part.State.Time != nil && part.State.Time.Start > 0 {
				start = part.State.Time.Start
			}
			if start <= 0 {
				start = now
			}
			end := now
			if end <= start {
				if notice.DurationMs > 0 {
					end = start + notice.DurationMs
				} else {
					end = start + 1
				}
			}
			if notice.HasExitCode {
				meta["exitCode"] = notice.ExitCode
				part.State.Status = "completed"
				part.State.Error = ""
				part.State.Output = notice.CleanOutput
			} else if notice.Failed {
				part.State.Status = "error"
				part.State.Error = firstNonEmptyStr(notice.CleanOutput, "background task failed")
				part.State.Output = ""
			} else {
				part.State.Status = "completed"
				part.State.Error = ""
				part.State.Output = notice.CleanOutput
			}
			part.State.Time = &PartTime{Start: start, End: end}
			part.State.Metadata = meta
			return []SSEEvent{partUpdated(*part)}
		}
	}

	// Unmatched (e.g. cross-turn) background task completion: keep visible as a
	// structured agent_report with explicit eventKind, exitCode, and summary.
	if strings.TrimSpace(notice.CleanOutput) == "" && !notice.HasExitCode {
		return nil
	}
	reportID := fmt.Sprintf("prt_%s_report_%d", t.messageID, su.StepIndex)
	meta := map[string]interface{}{
		"runner":    string(RuntimeAntigravity),
		"eventKind": "background_task",
		"taskId":    notice.TaskID,
		"sender":    sender,
	}
	if notice.HasExitCode {
		meta["exitCode"] = notice.ExitCode
	}
	if notice.StillRunning {
		meta["stillRunning"] = true
	}
	start, end := now, now+1
	if notice.DurationMs > 0 {
		start = now - notice.DurationMs
		end = now
	}
	status := "completed"
	errMsg := ""
	out := notice.CleanOutput
	if notice.Failed && !notice.HasExitCode {
		status = "error"
		errMsg = firstNonEmptyStr(notice.CleanOutput, "background task failed")
		out = ""
	}
	title := firstNonEmptyStr(summarizeAgyTaskOutputTitle(notice.CleanOutput), shortAgyTaskLabel(notice.TaskID))
	report := &MessagePart{
		ID:        reportID,
		SessionID: t.sessionID,
		MessageID: t.messageID,
		Type:      "tool",
		Tool:      "agent_report",
		CallID:    fmt.Sprintf("call_%s_%d", t.messageID, su.StepIndex),
		State: &ToolState{
			Status:   status,
			Title:    title,
			Input:    map[string]interface{}{"sender": sender},
			Output:   out,
			Error:    errMsg,
			Metadata: meta,
			Time:     &PartTime{Start: start, End: end},
		},
	}
	if _, exists := t.partsByID[reportID]; !exists {
		t.partOrder = append(t.partOrder, reportID)
	}
	t.partsByID[reportID] = report
	return []SSEEvent{partUpdated(*report)}
}

// handleAgyBackgroundTaskControlTool settles a tracked background task when
// the parent kills it via manage_task.
func (t *TurnTranslator) handleAgyBackgroundTaskControlTool(rawName string, params map[string]interface{}, now int64) []SSEEvent {
	if !strings.EqualFold(strings.TrimSpace(rawName), "manage_task") {
		return nil
	}
	act := strings.ToLower(strings.TrimSpace(firstString(params["Action"], params["action"])))
	if act != "kill" {
		return nil
	}
	rawID := strings.TrimSpace(firstString(params["TaskId"], params["taskId"], params["task_id"]))
	if rawID == "" {
		return nil
	}
	bg := t.agyBgTasks[rawID]
	if bg == nil && !strings.Contains(rawID, "/") {
		// Exact unique suffix match only when caller omitted "<conv>/".
		suffix := "/" + rawID
		var match *agyBackgroundTaskTrack
		for _, taskID := range t.agyBgTaskOrder {
			if strings.HasSuffix(taskID, suffix) {
				if match != nil {
					match = nil
					break
				}
				match = t.agyBgTasks[taskID]
			}
		}
		bg = match
	}
	if bg == nil || bg.daemon || bg.settled {
		return nil
	}
	bg.settled = true
	part := t.partsByID[bg.partID]
	if part == nil || part.State == nil {
		return nil
	}
	meta := cloneMetadata(part.State.Metadata)
	if partial, ok := meta["output"].(string); !ok || strings.TrimSpace(partial) == "" {
		if strings.TrimSpace(part.State.Output) != "" {
			meta["output"] = part.State.Output
		}
	}
	part.State.Output = ""
	meta["killed"] = true
	meta["outcome"] = "cancelled"
	start := bg.startMs
	if start <= 0 && part.State.Time != nil && part.State.Time.Start > 0 {
		start = part.State.Time.Start
	}
	if start <= 0 {
		start = now
	}
	part.State.Status = "error"
	part.State.Error = KilledBackgroundTaskError
	part.State.Time = &PartTime{Start: start, End: max(now, start+1)}
	part.State.Metadata = meta
	return []SSEEvent{partUpdated(*part)}
}

// finishAgyBackgroundTasks settles any non-daemon background task still marked
// running when the turn ends so completed turns do not leave stale spinners.
func (t *TurnTranslator) finishAgyBackgroundTasks(failed bool, now int64) []SSEEvent {
	var evts []SSEEvent
	for _, taskID := range t.agyBgTaskOrder {
		bg := t.agyBgTasks[taskID]
		if bg == nil || bg.daemon || bg.settled {
			continue
		}
		bg.settled = true
		part := t.partsByID[bg.partID]
		if part == nil || part.State == nil {
			continue
		}
		if part.State.Status != "running" && part.State.Status != "pending" {
			continue
		}
		meta := cloneMetadata(part.State.Metadata)
		if partial, ok := meta["output"].(string); ok && strings.TrimSpace(partial) != "" && strings.TrimSpace(part.State.Output) == "" {
			part.State.Output = partial
		}
		delete(meta, "output")
		start := bg.startMs
		if start <= 0 && part.State.Time != nil && part.State.Time.Start > 0 {
			start = part.State.Time.Start
		}
		if start <= 0 {
			start = now
		}
		if failed {
			part.State.Status = "error"
			if strings.TrimSpace(part.State.Error) == "" {
				part.State.Error = interruptedToolError
			}
		} else {
			part.State.Status = "completed"
			meta["backgroundRunning"] = true
		}
		part.State.Time = &PartTime{Start: start, End: max(now, start+1)}
		part.State.Metadata = meta
		evts = append(evts, partUpdated(*part))
	}
	return evts
}

func classifyAgySystemMessageEvent(sender, body string, isIdleNotice bool) string {
	s := strings.ToLower(strings.TrimSpace(sender))
	trimmedBody := strings.ToLower(strings.TrimSpace(body))
	if strings.Contains(s, "/timer") || strings.Contains(s, "/cron") || strings.Contains(s, "/schedule") ||
		strings.HasPrefix(trimmedBody, "[timer]") || strings.HasPrefix(trimmedBody, "[schedule]") || strings.HasPrefix(trimmedBody, "[cron]") ||
		strings.HasPrefix(trimmedBody, "scheduled task ") {
		return "schedule"
	}
	if isIdleNotice || (s != "" && s != "system" && !strings.Contains(s, "/")) {
		return "subagent_report"
	}
	return "system_notice"
}

func summarizeAgyTaskOutputTitle(output string) string {
	for _, raw := range strings.Split(strings.ReplaceAll(output, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if _, ok := parseCommandExitedLine(line); ok {
			continue
		}
		if strings.EqualFold(line, "command output:") || strings.HasPrefix(strings.ToLower(line), "duration:") || strings.HasPrefix(strings.ToLower(line), "log: file://") {
			continue
		}
		return truncateSummaryRunes(collapseSingleLine(line), 80)
	}
	return ""
}

func summarizeAgySystemMessageTitle(body string) string {
	for _, raw := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		for _, tag := range []string{"[Notice]", "[Message]", "[Timer]", "[Schedule]", "[Cron]"} {
			if rest, ok := cutPrefixFold(line, tag); ok {
				line = strings.TrimSpace(rest)
			}
		}
		line = strings.TrimLeft(line, "#*-•> ")
		line = strings.ReplaceAll(line, "**", "")
		line = collapseSingleLine(line)
		if line != "" {
			return truncateSummaryRunes(line, 80)
		}
	}
	return ""
}

func collapseSingleLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func truncateSummaryRunes(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return strings.TrimSpace(string(r[:maxRunes-1])) + "…"
}
