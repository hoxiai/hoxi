package runner

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/runner/taskledger"
)

const (
	taskLedgerFile           = taskledger.TaskLedgerFile
	taskLedgerVersion        = taskledger.TaskLedgerVersion
	maxAutoRestartRecoveries = taskledger.MaxAutoRestartRecoveries
)

var (
	// updateStepDrainTimeout bounds how long PrepareForRestart waits for an
	// actively running tool step to finish cleanly before stopping child processes.
	// Overridable via HOXI_RESTART_DRAIN_TIMEOUT_SEC (1..60s).
	updateStepDrainTimeout = 20 * time.Second
	// stepDrainPollInterval is the polling cadence while draining active tool steps.
	stepDrainPollInterval = 50 * time.Millisecond
	// restartResumeMaxAge bounds how old a graceful-restart checkpoint may be
	// and still auto-resume on the next Hoxi launch.
	restartResumeMaxAge = 30 * time.Minute
)

func effectiveStepDrainTimeout() time.Duration {
	if raw := strings.TrimSpace(os.Getenv("HOXI_RESTART_DRAIN_TIMEOUT_SEC")); raw != "" {
		if sec, err := strconv.Atoi(raw); err == nil && sec > 0 {
			if sec > 60 {
				sec = 60
			}
			return time.Duration(sec) * time.Second
		}
	}
	return updateStepDrainTimeout
}

type (
	InflightTurnEntry   = taskledger.InflightTurnEntry
	PromptReceipt       = taskledger.PromptReceipt
	InterruptedToolCall = taskledger.InterruptedToolCall
	taskLedgerDoc       = taskledger.Document
)

type taskLedgerStore struct {
	*taskledger.Store
	loadErr error
}

func newTaskLedgerStore(customStorePath string) *taskLedgerStore {
	st := taskledger.NewStore(customStorePath)
	return &taskLedgerStore{
		Store:   st,
		loadErr: st.LoadErr(),
	}
}

func (s *taskLedgerStore) peekRequest(kind, scope, clientRequestID, digest string, meta map[string]string) (RequestAdmissionOutcome, bool) {
	if s == nil {
		return RequestAdmissionOutcome{}, false
	}
	return s.Store.PeekRequest(kind, scope, clientRequestID, digest, meta)
}

func (s *taskLedgerStore) admitRequest(kind, scope, sessionID, clientRequestID, digest string, meta map[string]string) RequestAdmissionOutcome {
	if s == nil {
		return RequestAdmissionOutcome{State: RequestAdmissionNew}
	}
	return s.Store.AdmitRequest(kind, scope, sessionID, clientRequestID, digest, meta)
}

func (s *taskLedgerStore) completeRequest(kind, scope, sessionID, clientRequestID, digest string, httpStatus int, responseBody []byte, meta map[string]string) {
	if s != nil {
		s.Store.CompleteRequest(kind, scope, sessionID, clientRequestID, digest, httpStatus, responseBody, meta)
	}
}

func (s *taskLedgerStore) abortUncommittedRequest(kind, scope, clientRequestID string) {
	if s != nil {
		s.Store.AbortUncommittedRequest(kind, scope, clientRequestID)
	}
}

func (s *taskLedgerStore) markRequestUnknown(kind, scope, clientRequestID, message string) {
	if s != nil {
		s.Store.MarkRequestUnknown(kind, scope, clientRequestID, message)
	}
}

func (s *Service) hydrateReceiptsFromLedger() {}

func (s *Service) hasInFlightRunningToolPart(sessionID string) bool {
	if s == nil || sessionID == "" {
		return false
	}
	running := false
	s.store.VisitTurns(sessionID, func(rec SessionRecord) {
		for i := len(rec.Turns) - 1; i >= 0; i-- {
			t := rec.Turns[i]
			if t.Info.Role == "user" && !isInternalRecoveryMessageID(t.Info.ID) {
				break
			}
			for _, p := range t.Parts {
				if p.Type == "tool" && p.State != nil && p.State.Status == "running" {
					running = true
					return
				}
			}
		}
	})
	return running
}

// WaitForToolStepDrain waits up to maxWait for any actively executing tool call
// (excluding sessions paused on user approval/questions) to finish its current
// step before an update or restart stops child processes.
func (s *Service) WaitForToolStepDrain(ctx context.Context, maxWait time.Duration) bool {
	if s == nil || maxWait <= 0 {
		return !s.anyActiveToolStepRunning()
	}
	if !s.anyActiveToolStepRunning() {
		return true
	}
	if ctx != nil && ctx.Err() != nil {
		return false
	}
	deadline := time.Now().Add(maxWait)
	ticker := time.NewTicker(stepDrainPollInterval)
	defer ticker.Stop()
	for {
		if !s.anyActiveToolStepRunning() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return !s.anyActiveToolStepRunning()
		case <-ticker.C:
		}
	}
}

func (s *Service) anyActiveToolStepRunning() bool {
	s.mu.Lock()
	active := make([]*activeProcess, 0, len(s.procs))
	for _, ap := range s.procs {
		if ap != nil && !ap.wasAborted() && !ap.hasPendingError() {
			active = append(active, ap)
		}
	}
	s.mu.Unlock()
	for _, ap := range active {
		if s.awaitingUser(ap) {
			continue
		}
		if s.hasInFlightRunningToolPart(ap.sessionID) || s.hasRunningToolSubprocess(ap) {
			return true
		}
	}
	return false
}

// PrepareForRestart drains any fast in-flight tool step, records a graceful
// restart checkpoint for every still-running or boot-resuming turn on disk,
// and cleanly stops child processes while preserving their ledger checkpoints.
func (s *Service) PrepareForRestart(ctx context.Context) {
	s.PrepareForRestartWithExternalInflight(ctx, nil)
}

// PrepareForRestartWithExternalInflight behaves like PrepareForRestart while
// also persisting any host/MCP bridge tool calls that were still in flight
// after the graceful drain window expired.
func (s *Service) PrepareForRestartWithExternalInflight(ctx context.Context, extInflight map[string][]InterruptedToolCall) {
	s.PrepareForRestartWithRecovery(ctx, extInflight, nil)
}

// PrepareForRestartWithRecovery behaves like PrepareForRestartWithExternalInflight
// while also recording resumable durable workflow run IDs per session into the
// restart recovery checkpoint so callers can resume them immediately after restart.
func (s *Service) PrepareForRestartWithRecovery(
	ctx context.Context,
	extInflight map[string][]InterruptedToolCall,
	resumableRunsBySession map[string][]string,
) {
	if s == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.WaitForToolStepDrain(ctx, effectiveStepDrainTimeout())

	checkpoints := make(map[string]taskledger.RestartCheckpoint)
	mergeRunIDs := func(existing, extra []string) []string {
		if len(existing) == 0 && len(extra) == 0 {
			return nil
		}
		seen := make(map[string]bool, len(existing)+len(extra))
		out := make([]string, 0, len(existing)+len(extra))
		for _, id := range existing {
			if t := strings.TrimSpace(id); t != "" && !seen[t] {
				seen[t] = true
				out = append(out, t)
			}
		}
		for _, id := range extra {
			if t := strings.TrimSpace(id); t != "" && !seen[t] {
				seen[t] = true
				out = append(out, t)
			}
		}
		return out
	}

	s.pendingResumes.Range(func(sid string, e InflightTurnEntry) bool {
		checkpoints[sid] = taskledger.RestartCheckpoint{
			ExternalID:           e.ExternalID,
			InterruptedTools:     e.InterruptedTools,
			InterruptedSubagents: e.InterruptedSubagents,
			InterruptedSchedules: e.InterruptedSchedules,
			ResumableRunIDs:      mergeRunIDs(e.ResumableRunIDs, resumableRunsBySession[sid]),
		}
		return true
	})
	s.resumingFlights.Range(func(sid string, flight *resumeFlight) bool {
		if flight != nil {
			flight.markRestarting()
			flight.cancel()
		}
		extID := ""
		if rec, ok := s.store.Meta(sid); ok {
			extID = rec.ExternalID
		}
		cp := s.collectRestartCheckpoint(sid, extID, extInflight[sid])
		cp.ResumableRunIDs = mergeRunIDs(cp.ResumableRunIDs, resumableRunsBySession[sid])
		checkpoints[sid] = cp
		return true
	})

	s.mu.Lock()
	activeSessionIDs := make([]string, 0, len(s.procs))
	for _, ap := range s.procs {
		if ap != nil && !ap.wasAborted() && !ap.hasPendingError() {
			ap.markRestarting()
			activeSessionIDs = append(activeSessionIDs, ap.sessionID)
		}
	}
	s.mu.Unlock()

	for _, sid := range activeSessionIDs {
		extID := ""
		if rec, ok := s.store.Meta(sid); ok {
			extID = rec.ExternalID
		}
		cp := s.collectRestartCheckpoint(sid, extID, extInflight[sid])
		cp.ResumableRunIDs = mergeRunIDs(cp.ResumableRunIDs, resumableRunsBySession[sid])
		checkpoints[sid] = cp
	}

	if len(checkpoints) > 0 && s.ledger != nil {
		s.ledger.MarkGracefulRestartWithCheckpoint(checkpoints)
	}

	s.CloseAll()
}

func (s *Service) collectRestartCheckpoint(sessionID, externalID string, extTools []InterruptedToolCall) taskledger.RestartCheckpoint {
	cp := taskledger.RestartCheckpoint{ExternalID: externalID}
	seenTools := make(map[string]bool)
	appendTool := func(t InterruptedToolCall) {
		t.Tool = strings.TrimSpace(t.Tool)
		if t.Tool == "" {
			return
		}
		key := t.Tool + "|" + t.CallID + "|" + t.Server
		if seenTools[key] {
			return
		}
		seenTools[key] = true
		cp.InterruptedTools = append(cp.InterruptedTools, t)
	}

	// Capture active child subagent sessions spawned under sessionID.
	s.mu.Lock()
	activeProcs := make([]string, 0, len(s.procs))
	for sid, ap := range s.procs {
		if ap != nil && !ap.wasAborted() && !ap.hasPendingError() {
			activeProcs = append(activeProcs, sid)
		}
	}
	s.mu.Unlock()
	for _, childSID := range activeProcs {
		if childSID == sessionID {
			continue
		}
		if meta, ok := s.store.Meta(childSID); ok && meta.Subagent && meta.ParentID == sessionID {
			cp.InterruptedSubagents = append(cp.InterruptedSubagents, taskledger.InterruptedSubagent{
				ID:   childSID,
				Role: strings.TrimSpace(meta.Title),
			})
		}
	}

	// Inspect the current turn's tool parts for still-running tools, subagents,
	// and un-cancelled in-session schedules.
	nowMs := time.Now().UnixMilli()
	cancelledTasks := make(map[string]bool)
	type trackedSchedule struct {
		callID string
		taskID string
		sch    taskledger.InterruptedSchedule
	}
	var schedules []trackedSchedule
	s.store.VisitTurns(sessionID, func(rec SessionRecord) {
		for i := len(rec.Turns) - 1; i >= 0; i-- {
			t := rec.Turns[i]
			if t.Info.Role == "user" && !isInternalRecoveryMessageID(t.Info.ID) {
				break
			}
			for _, p := range t.Parts {
				if p.Type != "tool" || p.State == nil {
					continue
				}
				toolName := strings.TrimSpace(p.Tool)
				lowerTool := strings.ToLower(toolName)
				inputMap := p.State.Input

				if lowerTool == "manage_task" && inputMap != nil {
					act := strings.TrimSpace(firstString(inputMap["Action"], inputMap["action"]))
					tid := strings.TrimSpace(firstString(inputMap["TaskId"], inputMap["taskId"], inputMap["task_id"]))
					if strings.EqualFold(act, "kill") && tid != "" {
						cancelledTasks[tid] = true
					}
				}
				if lowerTool == "schedule" && inputMap != nil && p.State.Status != "error" {
					promptStr, _ := inputMap["Prompt"].(string)
					cronStr, _ := inputMap["CronExpression"].(string)
					var durMs int64
					switch d := inputMap["DurationSeconds"].(type) {
					case float64:
						durMs = int64(d * 1000)
					case int:
						durMs = int64(d) * 1000
					}
					// Skip one-shot timers that already elapsed before restart.
					if strings.TrimSpace(cronStr) == "" && durMs > 0 && p.State.Time != nil && p.State.Time.End > 0 && p.State.Time.End+durMs <= nowMs {
						continue
					}
					if strings.TrimSpace(promptStr) != "" || strings.TrimSpace(cronStr) != "" || durMs > 0 {
						callID := strings.TrimSpace(p.CallID)
						taskID := extractScheduledTaskID(p.State)
						schedules = append(schedules, trackedSchedule{
							callID: callID,
							taskID: taskID,
							sch: taskledger.InterruptedSchedule{
								ID:         firstNonEmptyStr(taskID, callID),
								Prompt:     truncateCheckpointText(promptStr, 160),
								Cron:       strings.TrimSpace(cronStr),
								DurationMs: durMs,
							},
						})
					}
				}

				if p.State.Status != "running" && p.State.Status != "pending" {
					continue
				}
				if lowerTool == "invoke_subagent" || lowerTool == "task" {
					role := ""
					prompt := ""
					if inputMap != nil {
						if r, ok := inputMap["Role"].(string); ok {
							role = strings.TrimSpace(r)
						}
						if pr, ok := inputMap["Prompt"].(string); ok {
							prompt = truncateCheckpointText(pr, 160)
						} else if pr, ok := inputMap["prompt"].(string); ok {
							prompt = truncateCheckpointText(pr, 160)
						}
					}
					cp.InterruptedSubagents = append(cp.InterruptedSubagents, taskledger.InterruptedSubagent{
						ID:     strings.TrimSpace(p.CallID),
						Role:   role,
						Prompt: prompt,
					})
				}
				appendTool(InterruptedToolCall{
					Tool:      toolName,
					CallID:    strings.TrimSpace(p.CallID),
					Summary:   summarizeToolInputForCheckpoint(inputMap),
					Uncertain: isPotentiallyCommittedRemoteTool(lowerTool),
				})
			}
		}
	})
	for _, item := range schedules {
		if (item.callID != "" && cancelledTasks[item.callID]) || (item.taskID != "" && cancelledTasks[item.taskID]) {
			continue
		}
		cp.InterruptedSchedules = append(cp.InterruptedSchedules, item.sch)
	}
	for _, ext := range extTools {
		ext.Uncertain = true
		appendTool(ext)
	}
	return cp
}

var (
	scheduleTaskIDKVRe   = regexp.MustCompile(`(?i)\b(?:task[_-]?id)\b\s*[:=]\s*["']?([A-Za-z0-9._:/-]+)["']?`)
	scheduleTaskIDPathRe = regexp.MustCompile(`\b([A-Za-z0-9_-]+/task-\d+)\b`)
)

func extractScheduledTaskID(state *ToolState) string {
	if state == nil {
		return ""
	}
	if state.Metadata != nil {
		if id := strings.TrimSpace(firstString(
			state.Metadata["taskId"],
			state.Metadata["taskID"],
			state.Metadata["TaskId"],
			state.Metadata["task_id"],
			state.Metadata["id"],
		)); id != "" {
			return id
		}
	}
	out := strings.TrimSpace(state.Output)
	if out == "" {
		return ""
	}
	if m := scheduleTaskIDKVRe.FindStringSubmatch(out); len(m) == 2 {
		return strings.TrimSpace(m[1])
	}
	if m := scheduleTaskIDPathRe.FindStringSubmatch(out); len(m) == 2 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

func isPotentiallyCommittedRemoteTool(lowerTool string) bool {
	if lowerTool == "" {
		return false
	}
	if strings.Contains(lowerTool, "mcp") || strings.Contains(lowerTool, "upload") ||
		strings.Contains(lowerTool, "publish") || strings.Contains(lowerTool, "create") ||
		strings.Contains(lowerTool, "save") || strings.Contains(lowerTool, "update") ||
		strings.Contains(lowerTool, "delete") || strings.Contains(lowerTool, "write") ||
		strings.Contains(lowerTool, "submit") || strings.Contains(lowerTool, "post") {
		return true
	}
	return false
}

func summarizeToolInputForCheckpoint(in map[string]any) string {
	if len(in) == 0 {
		return ""
	}
	for _, k := range []string{"url", "localFilePath", "path", "filePath", "command", "name", "title", "id", "slug"} {
		if v, ok := in[k]; ok {
			s := strings.TrimSpace(fmt.Sprint(v))
			if s != "" && s != "<nil>" {
				return fmt.Sprintf("%s=%s", k, truncateCheckpointText(s, 80))
			}
		}
	}
	return ""
}

func truncateCheckpointText(s string, maxLen int) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	if maxLen <= 0 || len(s) <= maxLen {
		return s
	}
	return strings.TrimSpace(s[:maxLen]) + "..."
}
