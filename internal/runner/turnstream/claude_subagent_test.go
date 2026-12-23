package turnstream

import (
	"strings"
	"testing"
)

// testdata/claude_subagent.ndjson is a real Claude Code (haiku) stream for a
// prompt that launches one foreground `Agent` subagent which runs Bash + Read.
const claudeAgentCall = "toolu_01JmgWEGdMGnxScFoaRDSA9v"

func TestClaudeRecordedAgentSubagentGetsItsOwnChildSession(t *testing.T) {
	t.Parallel()
	tr := NewTurnTranslator("ses_cld", string(RuntimeClaudeCode), "msg_turn", "msg_user", "claude-code", "haiku", "build", "")
	children := &childRecorder{}
	tr.CreateChild = children.create
	var all []SSEEvent
	for _, line := range readFixtureLines(t, "testdata/claude_subagent.ndjson") {
		all = append(all, tr.FeedLine(line)...)
	}

	task := tr.partsByID["prt_tool_"+claudeAgentCall]
	if task == nil || task.Tool != "task" {
		t.Fatalf("the Agent tool must render as a task card, got %+v", task)
	}
	if len(children.specs) != 1 || children.specs[0].Title != "List functions in calc.py" || !strings.Contains(children.specs[0].Prompt, "Read tool") {
		t.Fatalf("one child session with the subagent prompt expected, got %+v", children.specs)
	}
	if task.State.Metadata["sessionId"] != "ses_agy_child_1" {
		t.Fatalf("task must link its child session: %+v", task.State.Metadata)
	}
	if task.State.Status != "completed" || !strings.HasPrefix(task.State.Output, "`calc.py` defines two functions") || strings.Contains(task.State.Output, "Subagent hand-back") {
		t.Fatalf("task must complete with the unwrapped report, got %q", task.State.Output)
	}

	for _, p := range tr.partsByID {
		if p.Tool == "bash" || p.Tool == "read" {
			t.Fatalf("subagent steps must not be flattened into the parent: %+v", p)
		}
	}
	child := tr.children[claudeAgentCall]
	var tools []string
	for _, p := range child.parts {
		if p.Type == "tool" {
			if p.State.Status != "completed" {
				t.Fatalf("child step must complete from its tool_result: %+v", p.State)
			}
			tools = append(tools, p.Tool)
		}
	}
	if len(tools) != 2 || !child.closed {
		t.Fatalf("child session must hold the Bash and Read steps and be closed, got %v", tools)
	}
	if !hasStatus(all, "ses_agy_child_1", "idle") {
		t.Fatal("child session must go idle once the subagent reports")
	}
	var parentTextParts int
	for _, p := range tr.partsByID {
		if p.Type == "text" {
			parentTextParts++
		}
	}
	if !tr.IsTurnFinished() || !tr.hasTextPart || parentTextParts != 1 {
		t.Fatalf("the parent's own reply must render exactly once, got textParts=%d", parentTextParts)
	}
}

func TestClaudeBackgroundAgentWaitsForTaskNotification(t *testing.T) {
	t.Parallel()
	tr := NewTurnTranslator("ses_cld", string(RuntimeClaudeCode), "msg_turn", "msg_user", "claude-code", "haiku", "build", "")
	tr.CreateChild = (&childRecorder{}).create
	tr.FeedLine(`{"type":"assistant","message":{"id":"m1","content":[{"type":"tool_use","id":"tu1","name":"Agent","input":{"description":"bg","prompt":"p","run_in_background":true}}]}}`)
	tr.FeedLine(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tu1","content":"Async agent launched"}]}}`)
	if st := tr.partsByID["prt_tool_tu1"].State.Status; st != "running" {
		t.Fatalf("a background launch acknowledgement must not complete the task, got %q", st)
	}
	tr.FeedLine(`{"type":"system","subtype":"task_notification","tool_use_id":"tu1","status":"completed","summary":"all done"}`)
	if p := tr.partsByID["prt_tool_tu1"]; p.State.Status != "completed" || p.State.Output != "all done" {
		t.Fatalf("task_notification must deliver the report, got %+v", p.State)
	}
}

func TestClaudeSubagentReportUnwrapsHandBackFrame(t *testing.T) {
	t.Parallel()
	framed := "[Subagent hand-back] header text. The report follows:\n  line one\n  \n  - item\nagentId: abc (use SendMessage)\n<usage>x</usage>"
	if got := claudeSubagentReport(framed); got != "line one\n\n- item" {
		t.Fatalf("got %q", got)
	}
	if got := claudeSubagentReport("plain report"); got != "plain report" {
		t.Fatalf("got %q", got)
	}
}

func TestClaudeBackgroundAgentLaunchErrorSettlesTaskAndChild(t *testing.T) {
	t.Parallel()
	tr := NewTurnTranslator("ses_cld", string(RuntimeClaudeCode), "msg_turn", "msg_user", "claude-code", "haiku", "build", "")
	tr.CreateChild = (&childRecorder{}).create

	tr.FeedLine(`{"type":"assistant","message":{"id":"m1","content":[{"type":"tool_use","id":"tu_bg_err","name":"Agent","input":{"description":"bg fail","prompt":"p","run_in_background":true}}]}}`)
	evts := tr.FeedLine(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tu_bg_err","content":"depth limit exceeded","is_error":true}]}}`)

	part := tr.partsByID["prt_tool_tu_bg_err"]
	if part == nil || part.State == nil || part.State.Status != "error" || !strings.Contains(part.State.Error, "depth limit") {
		t.Fatalf("failed background Agent launch must settle as error, got %+v", part)
	}
	child := tr.children["tu_bg_err"]
	if child == nil || !child.closed {
		t.Fatalf("failed background Agent child session must close immediately")
	}
	if !hasStatus(evts, child.info.ID, "idle") {
		t.Fatalf("expected idle status for failed background child %q", child.info.ID)
	}
}

func TestClaudeSubagentSendMessageContinuationAndTaskNotificationByTaskID(t *testing.T) {
	t.Parallel()
	tr := NewTurnTranslator("ses_cld", string(RuntimeClaudeCode), "msg_turn", "msg_user", "claude-code", "haiku", "build", "")
	children := &childRecorder{}
	tr.CreateChild = children.create
	var boundChildID, boundExtID string
	tr.UpdateChildExternalID = func(childID, externalID string) {
		boundChildID, boundExtID = childID, externalID
	}

	// Launch two subagents: A completes first, B stays running in background.
	tr.FeedLine(`{"type":"assistant","message":{"id":"m1","content":[{"type":"tool_use","id":"tu_a","name":"Agent","input":{"description":"Sub A","prompt":"inspect a"}}]}}`)
	tr.FeedLine(`{"type":"system","subtype":"task_started","task_id":"agent_aaa","tool_use_id":"tu_a","is_backgrounded":false}`)
	tr.FeedLine(`{"type":"assistant","parent_tool_use_id":"tu_a","agent_id":"agent_aaa","message":{"id":"mc1","content":[{"type":"tool_use","id":"tu_inner_1","name":"Read","input":{"file_path":"a.go"}}]}}`)
	if got := tr.LookupSubagentSessionID("agent_aaa", ""); got != "ses_agy_child_1" {
		t.Fatalf("LookupSubagentSessionID by agent_id = %q, want ses_agy_child_1", got)
	}
	if got := tr.LookupSubagentSessionID("", "tu_inner_1"); got != "ses_agy_child_1" {
		t.Fatalf("LookupSubagentSessionID by tool_use_id = %q, want ses_agy_child_1", got)
	}
	if boundChildID != "ses_agy_child_1" || boundExtID != "agent_aaa" {
		t.Fatalf("UpdateChildExternalID = (%q, %q), want (ses_agy_child_1, agent_aaa)", boundChildID, boundExtID)
	}
	tr.FeedLine(`{"type":"user","parent_tool_use_id":"tu_a","agent_id":"agent_aaa","message":{"content":[{"type":"tool_result","tool_use_id":"tu_inner_1","content":"ok"}]}}`)
	tr.FeedLine(`{"type":"system","subtype":"task_notification","task_id":"agent_aaa","tool_use_id":"tu_a","status":"completed","summary":"Need clarification"}`)
	tr.FeedLine(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tu_a","content":"Need clarification\nagentId: agent_aaa (use SendMessage)"}]}}`)

	// Start sibling B in background while A is resumed via SendMessage.
	tr.FeedLine(`{"type":"assistant","message":{"id":"m2","content":[{"type":"tool_use","id":"tu_b","name":"Agent","input":{"description":"Sub B","prompt":"inspect b","run_in_background":true}}]}}`)
	tr.FeedLine(`{"type":"system","subtype":"task_started","task_id":"agent_bbb","tool_use_id":"tu_b","is_backgrounded":true}`)
	tr.FeedLine(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tu_b","content":"Async agent launched"}]}}`)

	// Parent sends follow-up to A via SendMessage (tu_send_a).
	tr.FeedLine(`{"type":"assistant","message":{"id":"m3","content":[{"type":"tool_use","id":"tu_send_a","name":"SendMessage","input":{"to":"agent_aaa","message":"use docs/spec.md"}}]}}`)
	reopenEvts := tr.FeedLine(`{"type":"assistant","parent_tool_use_id":"tu_send_a","agent_id":"agent_aaa","message":{"id":"mc2","content":[{"type":"tool_use","id":"tu_inner_2","name":"Read","input":{"file_path":"docs/spec.md"}}]}}`)
	if !hasStatus(reopenEvts, "ses_agy_child_1", "busy") {
		t.Fatalf("continuing A via SendMessage must reopen its child session as busy")
	}
	if st := tr.partsByID["prt_tool_tu_a"].State.Status; st != "running" {
		t.Fatalf("resumed task A must return to running, got %q", st)
	}
	if got := tr.LookupSubagentSessionID("", "tu_inner_2"); got != "ses_agy_child_1" {
		t.Fatalf("follow-up tool call must resolve to original child ses_agy_child_1, got %q", got)
	}
	tr.FeedLine(`{"type":"user","parent_tool_use_id":"tu_send_a","agent_id":"agent_aaa","message":{"content":[{"type":"tool_result","tool_use_id":"tu_inner_2","content":"spec content"}]}}`)

	// Follow-up completion arrives with task_id only (or SendMessage tool_use_id).
	doneEvts := tr.FeedLine(`{"type":"system","subtype":"task_notification","task_id":"agent_aaa","tool_use_id":"tu_send_a","status":"completed","summary":"A final report"}`)
	if !hasStatus(doneEvts, "ses_agy_child_1", "idle") {
		t.Fatalf("expected child A to return to idle after follow-up completion")
	}
	if partA := tr.partsByID["prt_tool_tu_a"]; partA.State.Status != "completed" || partA.State.Output != "A final report" {
		t.Fatalf("task A must update with follow-up report, got %+v", partA.State)
	}
	if partB := tr.partsByID["prt_tool_tu_b"]; partB.State.Status != "running" || tr.children["tu_b"].closed {
		t.Fatalf("sibling B must remain running and untouched, got status=%q closed=%v", partB.State.Status, tr.children["tu_b"].closed)
	}
}

func TestClaudeSubagentTaskStopAndEmptyNotificationBackfill(t *testing.T) {
	t.Parallel()
	tr := NewTurnTranslator("ses_cld", string(RuntimeClaudeCode), "msg_turn", "msg_user", "claude-code", "haiku", "build", "")
	tr.CreateChild = (&childRecorder{}).create

	// Foreground task with empty task_notification summary before real tool_result report.
	tr.FeedLine(`{"type":"assistant","message":{"id":"m1","content":[{"type":"tool_use","id":"tu_fg","name":"Agent","input":{"description":"fg","prompt":"p"}}]}}`)
	tr.FeedLine(`{"type":"system","subtype":"task_notification","task_id":"agent_fg","tool_use_id":"tu_fg","status":"completed","summary":""}`)
	tr.FeedLine(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tu_fg","content":"Real foreground report\nagentId: agent_fg"}]}}`)
	if got := tr.partsByID["prt_tool_tu_fg"].State.Output; !strings.Contains(got, "Real foreground report") {
		t.Fatalf("expected tool_result to backfill empty task_notification output, got %q", got)
	}

	// Background task stopped via TaskStop: denied TaskStop keeps it running, succeeded TaskStop settles it.
	tr.FeedLine(`{"type":"assistant","message":{"id":"m2","content":[{"type":"tool_use","id":"tu_bg","name":"Agent","input":{"description":"bg","prompt":"p","run_in_background":true}}]}}`)
	tr.FeedLine(`{"type":"system","subtype":"task_started","task_id":"agent_bg","tool_use_id":"tu_bg","is_backgrounded":true}`)
	tr.FeedLine(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tu_bg","content":"Async agent launched"}]}}`)

	tr.FeedLine(`{"type":"assistant","message":{"id":"m3","content":[{"type":"tool_use","id":"tu_stop_fail","name":"TaskStop","input":{"task_id":"agent_bg"}}]}}`)
	tr.FeedLine(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tu_stop_fail","content":"denied","is_error":true}]}}`)
	if st := tr.partsByID["prt_tool_tu_bg"].State.Status; st != "running" {
		t.Fatalf("failed TaskStop must not settle running task, got %q", st)
	}

	tr.FeedLine(`{"type":"assistant","message":{"id":"m4","content":[{"type":"tool_use","id":"tu_stop_ok","name":"TaskStop","input":{"task_id":"agent_bg"}}]}}`)
	tr.FeedLine(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tu_stop_ok","content":"stopped"}]}}`)
	bgPart := tr.partsByID["prt_tool_tu_bg"]
	if bgPart.State.Status != "error" || bgPart.State.Error != StoppedSubagentError ||
		bgPart.State.Metadata["killed"] != true || bgPart.State.Metadata["outcome"] != "cancelled" ||
		!tr.children["tu_bg"].closed || tr.children["tu_bg"].asst.Finish != "aborted" {
		t.Fatalf("successful TaskStop must settle running background task as cancelled/aborted, got part=%+v childFinish=%q closed=%v",
			bgPart.State, tr.children["tu_bg"].asst.Finish, tr.children["tu_bg"].closed)
	}

	// Stopped task_notification must also mark the subagent stopped/aborted rather than completed.
	tr.FeedLine(`{"type":"assistant","message":{"id":"m5","content":[{"type":"tool_use","id":"tu_bg2","name":"Agent","input":{"description":"bg2","prompt":"p","run_in_background":true}}]}}`)
	tr.FeedLine(`{"type":"system","subtype":"task_started","task_id":"agent_bg2","tool_use_id":"tu_bg2","is_backgrounded":true}`)
	tr.FeedLine(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tu_bg2","content":"Async agent launched"}]}}`)
	tr.FeedLine(`{"type":"system","subtype":"task_notification","task_id":"agent_bg2","tool_use_id":"tu_bg2","status":"stopped","summary":"killed by user"}`)
	bg2 := tr.partsByID["prt_tool_tu_bg2"]
	if bg2.State.Status != "error" || bg2.State.Error != "killed by user" ||
		bg2.State.Metadata["killed"] != true || tr.children["tu_bg2"].asst.Finish != "aborted" {
		t.Fatalf("stopped task_notification must not mark subagent completed, got part=%+v childFinish=%q",
			bg2.State, tr.children["tu_bg2"].asst.Finish)
	}
}
