package turnstream

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgySubagentMultiTurnSendMessageDoesNotHijackSibling(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMINI_HOME", home)

	logDirA := agyTranscriptLogDir(filepath.Join(home, "antigravity-cli", "brain"), agyBugConv)
	if err := os.MkdirAll(logDirA, 0o700); err != nil {
		t.Fatal(err)
	}
	logPathA := filepath.Join(logDirA, "transcript.jsonl")
	appendRows := func(path string, rows []string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString(strings.Join(rows, "\n") + "\n")
		_ = f.Close()
	}

	stepContent := map[int]string{
		// Step 4: Batch A sends first send_message asking parent for spec.
		4: "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-29T14:13:59Z sender=" + agyBugConv + " priority=MESSAGE_PRIORITY_HIGH content=Cannot read parent scratch spec. Please paste it.\n</SYSTEM_MESSAGE>",
		// Step 5: Antigravity immediately emits idle notice for Batch A right after send_message.
		5: "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-29T14:13:59Z sender=system priority=MESSAGE_PRIORITY_HIGH content=Subagent " + agyBugConv + " has gone idle. This was the subagent's most recent response: Waiting for spec.\n</SYSTEM_MESSAGE>",
		// Step 8: Batch A finishes turn 2 and sends completion report while Batch B is still running.
		8: "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-29T14:17:20Z sender=" + agyBugConv + " priority=MESSAGE_PRIORITY_HIGH content=Batch A clean-room implementation complete.\n</SYSTEM_MESSAGE>",
		// Step 9: Batch B finishes and sends its own completion report.
		9: "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-29T14:18:41Z sender=" + agyDocsConv + " priority=MESSAGE_PRIORITY_HIGH content=Batch B clean-room implementation complete.\n</SYSTEM_MESSAGE>",
	}

	tr, _ := newAgyTestTranslator(func(conv string, step int) string {
		if conv != agyParentConv {
			return ""
		}
		return stepContent[step]
	})

	tr.FeedLine(`{"event":"init","conversation_id":"` + agyParentConv + `","init":{"model":"gemini-4-neon-xhigh"}}`)

	// Step 2: dispatch Batch A.
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":2,"state":"ACTIVE","step_type":"tool","tool_name":"invoke_subagent","tool_info":{"name":"invoke_subagent","parameters":{"Role":"Batch A","TypeName":"self","Prompt":"Implement A"}}}}`)
	outA := `Created the following subagent:\n{\n  \"conversationId\": \"` + agyBugConv + `\"\n}`
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":2,"state":"DONE","step_type":"tool","tool_name":"invoke_subagent","tool_info":{"name":"invoke_subagent","output":"` + outA + `"}}}`)

	// Turn 1 transcript for Batch A.
	appendRows(logPathA, []string{
		`{"step_index":1,"type":"PLANNER_RESPONSE","content":"Asking parent","tool_calls":[{"name":"send_message","args":{"Recipient":"\"` + agyParentConv + `\""}}]}`,
		`{"step_index":2,"type":"GENERIC","content":"Message sent"}`,
	})
	tr.PollSubagentActivity()

	// Step 4: Batch A sends question -> settles A for now.
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":4,"state":"DONE","step_type":"system_message"}}`)
	partA := tr.partsByID["prt_msg_turn_tool_2_0"]
	if partA == nil || partA.State.Status != "completed" || !strings.Contains(partA.State.Output, "Cannot read parent scratch spec") {
		t.Fatalf("Batch A must record first message, got %+v", partA)
	}

	// Step 5: redundant idle notice for Batch A must NOT overwrite the send_message
	// report and must NOT emit an orphan agent_report card.
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":5,"state":"DONE","step_type":"system_message"}}`)
	if !strings.Contains(partA.State.Output, "Cannot read parent scratch spec") {
		t.Fatalf("idle notice clobbered Batch A's send_message output: %q", partA.State.Output)
	}
	if tr.partsByID["prt_msg_turn_report_5"] != nil {
		t.Fatalf("redundant idle notice must not create an agent_report card")
	}

	// Step 6: parent sends send_message waking Batch A back up.
	wakeEvts := tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":6,"state":"DONE","step_type":"tool","tool_name":"send_message","tool_info":{"name":"send_message","parameters":{"Recipient":"` + agyBugConv + `","Message":"Here is the spec"}}}}`)
	if partA.State.Status != "running" || partA.State.Time.End != 0 {
		t.Fatalf("send_message to Batch A must reactivate it to running, got %+v", partA.State)
	}
	if !hasStatus(wakeEvts, "ses_agy_child_1", "busy") {
		t.Fatalf("reactivating Batch A must mark its child session busy again")
	}

	// Step 7: parent dispatches Batch B while Batch A is running turn 2.
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":7,"state":"ACTIVE","step_type":"tool","tool_name":"invoke_subagent","tool_info":{"name":"invoke_subagent","parameters":{"Role":"Batch B","TypeName":"self","Prompt":"Implement B"}}}}`)
	outB := `Created the following subagent:\n{\n  \"conversationId\": \"` + agyDocsConv + `\"\n}`
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":7,"state":"DONE","step_type":"tool","tool_name":"invoke_subagent","tool_info":{"name":"invoke_subagent","output":"` + outB + `"}}}`)

	// Turn 2 transcript for Batch A (writing actual files!) must be picked up by polling.
	appendRows(logPathA, []string{
		`{"step_index":5,"type":"PLANNER_RESPONSE","content":"Writing implementation","tool_calls":[{"name":"write_file","args":{"Path":"\"pkg/a.go\""}}]}`,
		`{"step_index":6,"type":"GENERIC","content":"Created file."}`,
	})
	pollEvts := tr.PollSubagentActivity()
	if len(eventsFor(pollEvts, "ses_agy_child_1")) == 0 {
		t.Fatalf("poller must resume mirroring Batch A's turn 2 transcript after reactivation")
	}
	childA := tr.children["prt_msg_turn_tool_2_0"]
	if childA.parts[childA.partID("tool_5_0")] == nil {
		t.Fatalf("expected turn 2 write_file tool mirrored in Batch A child session")
	}

	// Step 8: Batch A sends its final completion report. Must land on A, NEVER on B!
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":8,"state":"DONE","step_type":"system_message"}}`)
	partB := tr.partsByID["prt_msg_turn_tool_7_0"]
	if partA.State.Status != "completed" || partA.State.Output != "Batch A clean-room implementation complete." {
		t.Fatalf("Batch A must receive its turn 2 report, got %+v", partA.State)
	}
	if partB.State.Status != "running" || partB.State.Output != "" {
		t.Fatalf("Batch A's report hijacked Batch B: %+v", partB.State)
	}

	// Step 9: Batch B finishes cleanly with its own report.
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":9,"state":"DONE","step_type":"system_message"}}`)
	if partB.State.Status != "completed" || partB.State.Output != "Batch B clean-room implementation complete." {
		t.Fatalf("Batch B must receive its own report, got %+v", partB.State)
	}
}

func TestAgyFollowUpMessageFromReportedSubagentNeverStealsSibling(t *testing.T) {
	t.Parallel()
	stepContent := map[int]string{
		4: "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-29T14:14:00Z sender=" + agyBugConv + " priority=MESSAGE_PRIORITY_HIGH content=Progress update 1.\n</SYSTEM_MESSAGE>",
		5: "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-29T14:14:01Z sender=system priority=MESSAGE_PRIORITY_HIGH content=Subagent " + agyBugConv + " has gone idle. This was the subagent's most recent response: Idle summary.\n</SYSTEM_MESSAGE>",
		6: "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-29T14:15:00Z sender=" + agyBugConv + " priority=MESSAGE_PRIORITY_HIGH content=Final report from A.\n</SYSTEM_MESSAGE>",
	}
	tr, _ := newAgyTestTranslator(func(_ string, step int) string { return stepContent[step] })
	for _, line := range agyDispatchLines() {
		tr.FeedLine(line)
	}

	// Subagent A sends progress update 1 -> settles A; B remains running.
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":4,"state":"DONE","step_type":"system_message"}}`)
	bug := tr.partsByID[agyBugTaskID]
	docs := tr.partsByID[agyDocsTaskID]
	if bug.State.Status != "completed" || docs.State.Status != "running" {
		t.Fatalf("after msg 1: bug=%q docs=%q", bug.State.Status, docs.State.Status)
	}

	// Subagent A's idle notice arrives while B is still running -> must NOT hijack B
	// and must NOT overwrite A's output.
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":5,"state":"DONE","step_type":"system_message"}}`)
	if docs.State.Status != "running" || docs.State.Output != "" {
		t.Fatalf("idle notice from A hijacked B: %+v", docs.State)
	}
	if bug.State.Output != "Progress update 1." {
		t.Fatalf("idle notice overwrote A's report: %q", bug.State.Output)
	}

	// Subagent A sends a second direct send_message (without an observed parent send_message)
	// while B is STILL running -> must update A itself and leave B running!
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":6,"state":"DONE","step_type":"system_message"}}`)
	if bug.State.Output != "Final report from A." {
		t.Fatalf("second direct message from A must update A, got %q", bug.State.Output)
	}
	if docs.State.Status != "running" || docs.State.Output != "" {
		t.Fatalf("second direct message from A hijacked B: %+v", docs.State)
	}
}

func TestAgyForeignSenderDoesNotHijackIdentifiedSubagent(t *testing.T) {
	t.Parallel()
	stepContent := map[int]string{
		4: "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-29T14:20:00Z sender=conv-previous-turn priority=MESSAGE_PRIORITY_HIGH content=Late message from earlier turn.\n</SYSTEM_MESSAGE>",
	}
	tr, _ := newAgyTestTranslator(func(_ string, step int) string { return stepContent[step] })
	for _, line := range agyDispatchLines() {
		tr.FeedLine(line)
	}

	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":4,"state":"DONE","step_type":"system_message"}}`)
	if tr.partsByID[agyBugTaskID].State.Status != "running" || tr.partsByID[agyDocsTaskID].State.Status != "running" {
		t.Fatalf("foreign sender hijacked identified subagents: bug=%+v docs=%+v", tr.partsByID[agyBugTaskID].State, tr.partsByID[agyDocsTaskID].State)
	}
	report := tr.partsByID["prt_msg_turn_report_4"]
	if report == nil || report.Tool != "agent_report" || report.State.Output != "Late message from earlier turn." {
		t.Fatalf("expected foreign sender preserved as agent_report, got %+v", report)
	}
}

func TestAgyManageSubagentsKillSettlesRunningAndPreservesCompleted(t *testing.T) {
	t.Parallel()
	stepContent := map[int]string{
		4: "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-29T14:20:00Z sender=" + agyBugConv + " priority=MESSAGE_PRIORITY_HIGH content=Bug audit complete.\n</SYSTEM_MESSAGE>",
	}
	tr, _ := newAgyTestTranslator(func(_ string, step int) string { return stepContent[step] })
	for _, line := range agyDispatchLines() {
		tr.FeedLine(line)
	}

	// Subagent A finishes normally.
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":4,"state":"DONE","step_type":"system_message"}}`)
	// Parent kills both A (already completed) and B (still running).
	evts := tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":5,"state":"DONE","step_type":"tool","tool_name":"manage_subagents","tool_info":{"name":"manage_subagents","parameters":{"Action":"kill","ConversationIds":["` + agyBugConv + `","` + agyDocsConv + `"]}}}}`)

	bug := tr.partsByID[agyBugTaskID]
	docs := tr.partsByID[agyDocsTaskID]
	if bug.State.Status != "completed" || bug.State.Output != "Bug audit complete." {
		t.Fatalf("killing already-completed subagent must preserve its report, got %+v", bug.State)
	}
	if docs.State.Status != "error" || docs.State.Error != StoppedSubagentError ||
		docs.State.Metadata["killed"] != true || docs.State.Metadata["outcome"] != "cancelled" ||
		!hasStatus(evts, "ses_agy_child_2", "idle") {
		t.Fatalf("killing running subagent must settle it as stopped error and idle its child session, got %+v", docs.State)
	}
	if child := tr.children[agyDocsTaskID]; child == nil || child.asst.Finish != "aborted" {
		t.Fatalf("killed subagent child session must finish as aborted, got %+v", child)
	}
}

func TestAgySubagentSettleDrainsMultiChunkTranscriptAndClosesLateTools(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMINI_HOME", home)
	logDir := agyTranscriptLogDir(filepath.Join(home, "antigravity-cli", "brain"), agyBugConv)
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(logDir, "transcript.jsonl")

	// Write > 1 MiB of rows so a single advanceAgySubagentLog call would truncate.
	var sb strings.Builder
	pad := strings.Repeat("x", 400*1024)
	for i := 1; i <= 4; i++ {
		fmt.Fprintf(&sb, "{\"step_index\":%d,\"type\":\"PLANNER_RESPONSE\",\"content\":\"chunk %d %s\",\"input_tokens\":100,\"output_tokens\":20}\n", i*2-1, i, pad)
	}
	sb.WriteString(`{"step_index":9,"type":"PLANNER_RESPONSE","content":"final step before report","tool_calls":[{"name":"write_file","args":{"Path":"\"done.go\""}}]}` + "\n")
	sb.WriteString(`{"step_index":10,"type":"GENERIC","content":"Created file."}` + "\n")
	if err := os.WriteFile(logPath, []byte(sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	stepContent := map[int]string{
		4: "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-29T14:25:00Z sender=" + agyBugConv + " priority=MESSAGE_PRIORITY_HIGH content=Done.\n</SYSTEM_MESSAGE>",
	}
	tr, _ := newAgyTestTranslator(func(_ string, step int) string { return stepContent[step] })
	for _, line := range agyDispatchLines() {
		tr.FeedLine(line)
	}

	// Settle without any prior PollSubagentActivity: drainAgySubagent must read all chunks.
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":4,"state":"DONE","step_type":"system_message"}}`)
	child := tr.children[agyBugTaskID]
	if child.parts[child.partID("tool_9_0")] == nil || child.parts[child.partID("tool_9_0")].State.Status != "completed" {
		t.Fatalf("expected multi-chunk drain to mirror final write_file past 1 MiB, got %+v", child.parts[child.partID("tool_9_0")])
	}

	// Append a late tool call without a GENERIC result after settle, then finish turn:
	// settleClosedChild must close that pending tool instead of leaving it stuck running.
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"step_index":11,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"go test\""}}]}` + "\n")
	_ = f.Close()

	tr.FeedLine(`{"event":"result","result":{"conversation_id":"` + agyParentConv + `","status":"SUCCESS","response":"all done"}}`)
	lateTool := child.parts[child.partID("tool_11_0")]
	if lateTool == nil || lateTool.State.Status == "running" {
		t.Fatalf("late-drained tool on closed child must not stay running, got %+v", lateTool)
	}
}

func TestAgySubagentDoneWithToolErrorDoesNotOpenChild(t *testing.T) {
	t.Parallel()
	tr := NewTurnTranslator("ses_agy_err_done", string(RuntimeAntigravity), "msg_turn", "msg_user", "antigravity", "gemini", "build", "")
	children := &childRecorder{}
	tr.CreateChild = children.create
	tr.LookupStep = func(string, int) string { return "" }

	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":2,"state":"DONE","step_type":"tool","tool_name":"invoke_subagent","tool_info":{"name":"invoke_subagent","parameters":{"Role":"Blocked Worker","Prompt":"run"},"error":{"message":"subagent dispatch denied"}}}}`)

	part := tr.partsByID["prt_msg_turn_tool_2_0"]
	if part == nil || part.State == nil || part.State.Status != "error" || !strings.Contains(part.State.Error, "denied") {
		t.Fatalf("invoke_subagent DONE with tool error must settle as error, got %+v", part)
	}
	if len(children.specs) != 0 {
		t.Fatalf("failed invoke_subagent must not open a child session, got %+v", children.specs)
	}
}

func TestAgySubagentPriorTurnSenderDoesNotMisbindNewUnidentifiedSubagent(t *testing.T) {
	t.Parallel()
	const priorConv = "99999999-9999-9999-9999-999999999999"
	steps := map[int]string{
		3: "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-29T10:00:05Z sender=system content=Subagent " + priorConv + " has gone idle.",
		4: "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-29T10:00:06Z sender=" + priorConv + " content=Delayed update from turn 1",
	}
	tr := NewTurnTranslator("ses_agy_turn2", string(RuntimeAntigravity), "msg_turn2", "msg_user2", "antigravity", "gemini", "build", "")
	tr.CreateChild = (&childRecorder{}).create
	tr.LookupStep = func(_ string, idx int) string { return steps[idx] }
	tr.IsKnownPriorSubagent = func(externalID string) bool { return externalID == priorConv }

	// Turn 2 launches a new subagent whose conversation_id is not yet known.
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":2,"state":"DONE","step_type":"tool","tool_name":"invoke_subagent","tool_info":{"name":"invoke_subagent","parameters":{"Role":"Turn 2 Worker","Prompt":"do turn 2"}}}}`)

	// Prior-turn idle notice must be ignored and must not bind onto Turn 2's subagent.
	if evts := tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":3,"state":"DONE","step_type":"system_message"}}`); len(evts) != 0 {
		t.Fatalf("prior-turn subagent idle notice must emit nothing, got %d events", len(evts))
	}
	// Prior-turn direct message must render as agent_report instead of hijacking Turn 2's unidentified subagent.
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":4,"state":"DONE","step_type":"system_message"}}`)

	turn2Track := tr.subagentByPart["prt_msg_turn2_tool_2_0"]
	if turn2Track == nil || turn2Track.conversationID != "" || turn2Track.reported {
		t.Fatalf("Turn 2 unidentified subagent must stay unbound and running, got %+v", turn2Track)
	}
	report := tr.partsByID["prt_msg_turn2_report_4"]
	if report == nil || report.Tool != "agent_report" || report.State.Output != "Delayed update from turn 1" {
		t.Fatalf("prior-turn direct message must remain visible as agent_report, got %+v", report)
	}
}

func TestAgySubagentDrainSkipsOversizedRowAndContinues(t *testing.T) {
	t.Parallel()
	logPath := filepath.Join(t.TempDir(), "transcript_full.jsonl")
	var sb strings.Builder
	// Single row larger than agySubagentLogChunk (1 MiB) followed by a normal trailing row.
	sb.WriteString(`{"step_index":1,"type":"GENERIC","content":"`)
	sb.WriteString(strings.Repeat("x", agySubagentLogChunk+16*1024))
	sb.WriteString("\"}\n")
	sb.WriteString(`{"step_index":2,"type":"PLANNER_RESPONSE","content":"Recovered after oversized row"}` + "\n")
	if err := os.WriteFile(logPath, []byte(sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	steps := map[int]string{
		3: "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-29T10:00:05Z sender=" + agyBugConv + " content=Done",
	}
	tr := NewTurnTranslator("ses_agy_oversize", string(RuntimeAntigravity), "msg_turn", "msg_user", "antigravity", "gemini", "build", "")
	tr.CreateChild = (&childRecorder{}).create
	tr.LookupStep = func(_ string, idx int) string { return steps[idx] }

	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":2,"state":"DONE","step_type":"subagent","subagent_info":{"subagents":[{"role":"Oversized Reader","conversation_id":"` + agyBugConv + `"}]}}}`)
	tr.subagentByConv[agyBugConv].logPath = logPath
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":3,"state":"DONE","step_type":"system_message"}}`)

	child := tr.children["prt_msg_turn_tool_2_0"]
	trailing := child.parts[child.partID("text_2")]
	if trailing == nil || trailing.Text != "Recovered after oversized row" {
		t.Fatalf("drain must skip single >1MiB row and continue reading subsequent rows, got %+v", trailing)
	}
}

func TestAgySubagentCrossTurnSendMessageReattachesPollingAndBusyLifecycle(t *testing.T) {
	t.Parallel()
	const priorConv = "88888888-8888-8888-8888-888888888888"
	const priorChildID = "ses_agy_prior_child"

	logPath := filepath.Join(t.TempDir(), "transcript_full.jsonl")
	// Turn 1 wrote steps 1..2; Turn 2 will append step 3..4.
	turn1Rows := strings.Join([]string{
		`{"step_index":1,"type":"PLANNER_RESPONSE","content":"Turn 1 answer","tool_calls":[{"name":"view_file","args":{"AbsolutePath":"\"a.go\""}}]}`,
		`{"step_index":2,"type":"GENERIC","content":"file contents"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(logPath, []byte(turn1Rows), 0o600); err != nil {
		t.Fatal(err)
	}

	steps := map[int]string{
		5: "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-29T10:05:00Z sender=" + priorConv + " content=Turn 2 follow-up complete",
	}
	children := &childRecorder{}
	tr := NewTurnTranslator("ses_agy_turn2_wake", string(RuntimeAntigravity), "msg_turn2", "msg_user2", "antigravity", "gemini", "build", "")
	tr.CreateChild = children.create
	tr.LookupStep = func(_ string, idx int) string { return steps[idx] }
	tr.LookupPriorSubagent = func(externalID string) (PriorSubagent, bool) {
		if externalID != priorConv {
			return PriorSubagent{}, false
		}
		return PriorSubagent{
			Info:          SessionInfo{ID: priorChildID, ParentID: "ses_agy_turn2_wake", Title: "Prior Worker", Mode: "build", ExternalID: priorConv},
			LastStepIndex: 2,
		}, true
	}

	// Turn 2 parent sends a follow-up message to the prior-turn subagent.
	wakeEvts := tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":2,"state":"DONE","step_type":"tool","tool_name":"send_message","tool_info":{"name":"send_message","parameters":{"Recipient":"` + priorConv + `","Message":"Check edge case"},"output":"sent"}}}`)
	if len(children.specs) != 0 {
		t.Fatalf("cross-turn wake must reuse persisted child instead of creating a duplicate, got %+v", children.specs)
	}
	sawBusy := false
	for _, e := range wakeEvts {
		if e.Type == "session.status" && e.Properties["sessionID"] == priorChildID {
			if st, ok := e.Properties["status"].(SessionStatus); ok && st.Type == "busy" {
				sawBusy = true
			}
		}
	}
	if !sawBusy {
		t.Fatalf("expected session.status busy for prior child %q on cross-turn send_message, got %+v", priorChildID, wakeEvts)
	}
	if got := tr.LookupSubagentSessionID(priorConv, ""); got != priorChildID {
		t.Fatalf("LookupSubagentSessionID(%q) = %q, want %q", priorConv, got, priorChildID)
	}

	// Point logPath to temp transcript and append Turn 2 rows (step 3 + 4).
	track := tr.subagentByConv[priorConv]
	if track == nil || track.reported {
		t.Fatalf("expected active reattached track for %q, got %+v", priorConv, track)
	}
	track.logPath = logPath
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"step_index":3,"type":"PLANNER_RESPONSE","content":"Turn 2 checking edge case","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"go test\""}}]}` + "\n")
	_, _ = f.WriteString(`{"step_index":4,"type":"GENERIC","content":"PASS"}` + "\n")
	_ = f.Close()

	// PollSubagentActivity must skip Turn 1 rows (step <= 2) and emit Turn 2 rows without panicking on nil parent task part.
	pollEvts := tr.PollSubagentActivity()
	if len(pollEvts) == 0 {
		t.Fatal("expected PollSubagentActivity to emit Turn 2 child events")
	}
	child := tr.children[track.partID]
	if child == nil {
		t.Fatalf("expected reattached childSink for %q", track.partID)
	}
	if child.parts[child.partID("text_1")] != nil {
		t.Fatalf("Turn 1 step_index 1 must be skipped on reattachment, got %+v", child.parts[child.partID("text_1")])
	}
	turn2Text := child.parts[child.partID("text_3")]
	if turn2Text == nil || turn2Text.Text != "Turn 2 checking edge case" {
		t.Fatalf("expected Turn 2 text_3 on reattached child, got %+v", turn2Text)
	}
	turn2Tool := child.parts[child.partID("tool_3_0")]
	if turn2Tool == nil || turn2Tool.State == nil || turn2Tool.State.Status != "completed" {
		t.Fatalf("expected Turn 2 tool_3_0 completed, got %+v", turn2Tool)
	}

	// Subagent reply settles child back to idle and emits a linked agent_report part on parent.
	settleEvts := tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":5,"state":"DONE","step_type":"system_message"}}`)
	sawIdle := false
	for _, e := range settleEvts {
		if e.Type == "session.status" && e.Properties["sessionID"] == priorChildID {
			if st, ok := e.Properties["status"].(SessionStatus); ok && st.Type == "idle" {
				sawIdle = true
			}
		}
	}
	if !sawIdle || !track.reported {
		t.Fatalf("expected reattached prior child to settle idle on reply, sawIdle=%v reported=%v", sawIdle, track.reported)
	}
	report := tr.partsByID["prt_msg_turn2_report_5"]
	if report == nil || report.Tool != "agent_report" || report.State.Output != "Turn 2 follow-up complete" {
		t.Fatalf("expected visible agent_report for reattached prior child reply, got %+v", report)
	}
	if report.State.Metadata["sessionId"] != priorChildID {
		t.Fatalf("expected agent_report metadata.sessionId=%q, got %+v", priorChildID, report.State.Metadata)
	}
}
