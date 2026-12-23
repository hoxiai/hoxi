package turnstream

import (
	"strings"
	"testing"
)

func TestAgyBackgroundRunCommandMergesCompletionIntoOriginalShellCard(t *testing.T) {
	t.Parallel()
	const taskLint = agyParentConv + "/task-2"
	const taskUnit = agyParentConv + "/task-3"

	steps := map[int]string{
		4: "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-21T06:49:52Z sender=" + taskLint + " priority=MESSAGE_PRIORITY_HIGH content=Task id \"" + taskLint + "\" finished with result:\nDuration: 4.2s\nCommand exited with code 0.\n\nCommand output:\nLint passed cleanly.\n\nLog: file:///Users/test/.gemini/antigravity-cli/brain/" + agyParentConv + "/.system_generated/tasks/task-2.log\n</SYSTEM_MESSAGE>",
		5: "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-21T06:49:55Z sender=" + taskUnit + " priority=MESSAGE_PRIORITY_HIGH content=Task id \"" + taskUnit + "\" finished with result:\nDuration: 6.5s\nCommand exited with code 1.\n\nCommand output:\nFAIL web/src/__tests__/tool-card-display.test.ts\n\nLog: file:///Users/test/.gemini/antigravity-cli/brain/" + agyParentConv + "/.system_generated/tasks/task-3.log\n</SYSTEM_MESSAGE>",
	}
	tr, _ := newAgyTestTranslator(func(conv string, step int) string {
		if conv != agyParentConv {
			return ""
		}
		return steps[step]
	})
	tr.FeedLine(`{"event":"init","conversation_id":"` + agyParentConv + `","init":{"model":"gemini-4-neon-xhigh"}}`)

	// Two commands overflow WaitMsBeforeAsync and transition into background tasks.
	bgLintOut := "Tool is running as a background task with task id: " + taskLint + "\nTask logs are available at: file:///tmp/task-2.log\nLog output:\nChecking lint..."
	bgUnitOut := "Tool is running as a background task with task id: " + taskUnit + "\nTask logs are available at: file:///tmp/task-3.log\nLog output:\nRunning tests..."

	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":2,"state":"ACTIVE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"npm run lint","toolSummary":"Run frontend lint checks"}}}}`)
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":2,"state":"DONE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"npm run lint","toolSummary":"Run frontend lint checks"},"output":"` + strings.ReplaceAll(bgLintOut, "\n", `\n`) + `"}}}`)

	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":3,"state":"ACTIVE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"npm test","toolSummary":"Run frontend unit tests"}}}}`)
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":3,"state":"DONE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"npm test","toolSummary":"Run frontend unit tests"},"output":"` + strings.ReplaceAll(bgUnitOut, "\n", `\n`) + `"}}}`)

	lintPart := tr.partsByID["prt_msg_turn_tool_2"]
	unitPart := tr.partsByID["prt_msg_turn_tool_3"]
	if lintPart == nil || lintPart.State.Status != "running" || lintPart.State.Metadata["output"] != "Checking lint..." {
		t.Fatalf("expected lintPart to remain running with partial metadata output, got %+v", lintPart)
	}
	if unitPart == nil || unitPart.State.Status != "running" || unitPart.State.Metadata["taskId"] != taskUnit {
		t.Fatalf("expected unitPart to remain running with taskId metadata, got %+v", unitPart)
	}

	// Completion system_messages merge back into original bash parts without emitting agent_report rows.
	evtsLint := tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":4,"state":"DONE","step_type":"system_message"}}`)
	evtsUnit := tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":5,"state":"DONE","step_type":"system_message"}}`)
	if len(evtsLint) != 1 || len(evtsUnit) != 1 {
		t.Fatalf("expected one updated shell event per completion, got lint=%d unit=%d", len(evtsLint), len(evtsUnit))
	}
	if tr.partsByID["prt_msg_turn_report_4"] != nil || tr.partsByID["prt_msg_turn_report_5"] != nil {
		t.Fatalf("same-turn background completions must not create orphan agent_report cards: %+v", tr.partOrder)
	}

	if lintPart.State.Status != "completed" || lintPart.State.Output != "Lint passed cleanly." || lintPart.State.Metadata["exitCode"] != 0 {
		t.Fatalf("unexpected settled lintPart: %+v", lintPart.State)
	}
	if _, hasTempOut := lintPart.State.Metadata["output"]; hasTempOut {
		t.Fatalf("settled background part must clear temporary metadata.output: %+v", lintPart.State.Metadata)
	}
	if unitPart.State.Status != "completed" || unitPart.State.Metadata["exitCode"] != 1 {
		t.Fatalf("expected unitPart completed with exitCode=1, got %+v", unitPart.State)
	}
	if !strings.Contains(unitPart.State.Output, "FAIL web/src/__tests__/tool-card-display.test.ts") || strings.Contains(unitPart.State.Output, ".system_generated/tasks") {
		t.Fatalf("expected cleaned diagnostic output without brain log URI, got %q", unitPart.State.Output)
	}
}

func TestAgyBackgroundTaskLazyTranscriptVerificationAndStillRunningUpdate(t *testing.T) {
	t.Parallel()
	const taskID = agyParentConv + "/task-2"

	steps := map[int]string{
		2: "Created At: 2026-12-21T06:49:00Z\nCompleted At: 2026-12-21T06:49:05Z\nTool is running as a background task with task id: " + taskID + "\nTask logs are available at: file:///tmp/task-2.log\n",
		3: "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-21T06:49:20Z sender=" + taskID + " priority=MESSAGE_PRIORITY_HIGH content=Task id \"" + taskID + "\" is still running.\nCommand output:\n50% complete\n</SYSTEM_MESSAGE>",
		4: "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-21T06:49:30Z sender=" + taskID + " priority=MESSAGE_PRIORITY_HIGH content=Task id \"" + taskID + "\" finished with result:\nCommand exited with code 0.\n\nCommand output:\n100% done\n</SYSTEM_MESSAGE>",
	}
	tr, _ := newAgyTestTranslator(func(conv string, step int) string {
		if conv != agyParentConv {
			return ""
		}
		return steps[step]
	})
	tr.FeedLine(`{"event":"init","conversation_id":"` + agyParentConv + `","init":{"model":"gemini-4-neon-xhigh"}}`)

	// Stdout omitted tool_info.output on DONE; lookupAgyBackgroundTask must verify via LookupStep.
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":2,"state":"DONE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"go test ./..."}}}}`)

	const progress = `{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":3,"state":"DONE","step_type":"system_message"}}`
	tr.FeedLine(progress)
	part := tr.partsByID["prt_msg_turn_tool_2"]
	if part == nil || part.State.Metadata["output"] != "Command output:\n50% complete" {
		t.Fatalf("expected still-running notification to update original part metadata, got %+v", part)
	}
	if tr.partsByID["prt_msg_turn_report_3"] != nil {
		t.Fatal("still-running notification must not emit agent_report")
	}

	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":4,"state":"DONE","step_type":"system_message"}}`)
	if part.State.Status != "completed" || part.State.Output != "100% done" || part.State.Metadata["exitCode"] != 0 {
		t.Fatalf("expected final completion merged into original part, got %+v", part.State)
	}
	if tr.partsByID["prt_msg_turn_report_4"] != nil {
		t.Fatal("completion must not emit orphan agent_report")
	}
	end := part.State.Time.End
	tr.FeedLine(progress)
	tr.FeedLine(`{"event":"result","result":{"conversation_id":"` + agyParentConv + `","status":"SUCCESS","response":"Done"}}`)
	if !tr.IsTurnFinished() || part.State.Status != "completed" || end == 0 || part.State.Time.End != end ||
		part.State.Output != "100% done" || part.State.Metadata["output"] != nil || part.State.Metadata["exitCode"] != 0 {
		t.Fatalf("replayed progress overwrote completed task: %+v", part.State)
	}
}

func TestAgyBackgroundDaemonAndTurnEndSettlementAndKill(t *testing.T) {
	t.Parallel()
	const daemonTask = agyParentConv + "/task-2"
	const killTask = agyParentConv + "/task-3"
	const openTask = agyParentConv + "/task-4"

	steps := map[int]string{
		6: "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-21T06:50:00Z sender=" + daemonTask + " priority=MESSAGE_PRIORITY_HIGH content=Task id \"" + daemonTask + "\" finished with result:\nCommand exited with code 137.\n\nCommand output:\nport in use\n</SYSTEM_MESSAGE>",
	}
	tr, _ := newAgyTestTranslator(func(conv string, step int) string {
		if conv != agyParentConv {
			return ""
		}
		return steps[step]
	})
	tr.FeedLine(`{"event":"init","conversation_id":"` + agyParentConv + `","init":{"model":"gemini-4-neon-xhigh"}}`)

	// Daemon settles immediately as completed, yet still absorbs a later crash notice.
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":2,"state":"DONE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"npm run dev","IsDaemon":true},"output":"Tool is running as a background task with task id: ` + daemonTask + `\nLog output:\nlistening :3000"}}}`)
	daemonPart := tr.partsByID["prt_msg_turn_tool_2"]
	if daemonPart.State.Status != "completed" || daemonPart.State.Metadata["daemon"] != true || daemonPart.State.Output != "listening :3000" {
		t.Fatalf("daemon command must complete immediately with daemon metadata, got %+v", daemonPart.State)
	}

	// Non-daemon task killed via manage_task settles immediately as cancelled error (not completed).
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":3,"state":"DONE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"sleep 60"},"output":"Tool is running as a background task with task id: ` + killTask + `\nLog output:\npartial stdout"}}}`)
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":5,"state":"DONE","step_type":"tool","tool_name":"manage_task","tool_info":{"name":"manage_task","parameters":{"Action":"kill","TaskId":"task-3"},"output":"killed"}}}`)
	killPart := tr.partsByID["prt_msg_turn_tool_3"]
	if killPart.State.Status != "error" || killPart.State.Error != KilledBackgroundTaskError ||
		killPart.State.Metadata["killed"] != true || killPart.State.Metadata["outcome"] != "cancelled" ||
		killPart.State.Metadata["output"] != "partial stdout" {
		t.Fatalf("manage_task kill must settle tracked task as cancelled error with preserved partial output, got %+v", killPart.State)
	}

	// Another non-daemon task stays running until turn ends cleanly.
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":4,"state":"DONE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"npm run watch"},"output":"Tool is running as a background task with task id: ` + openTask + `\nLog output:\nwatching"}}}`)

	// Daemon later crashes in the same turn -> updates daemonPart, no agent_report.
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":6,"state":"DONE","step_type":"system_message"}}`)
	if daemonPart.State.Metadata["exitCode"] != 137 || !strings.Contains(daemonPart.State.Output, "port in use") {
		t.Fatalf("daemon crash notice must update original daemon part, got %+v", daemonPart.State)
	}
	if tr.partsByID["prt_msg_turn_report_6"] != nil {
		t.Fatal("daemon crash notice must not spawn orphan agent_report")
	}

	// Clean turn end settles the still-running background task without error.
	tr.FeedLine(`{"event":"result","result":{"conversation_id":"` + agyParentConv + `","status":"SUCCESS","response":"Done"}}`)
	openPart := tr.partsByID["prt_msg_turn_tool_4"]
	if openPart.State.Status != "completed" || openPart.State.Metadata["backgroundRunning"] != true || openPart.State.Output != "watching" {
		t.Fatalf("clean turn end must settle still-running background task as completed, got %+v", openPart.State)
	}

	// Failed/aborted turn end settles still-running background task as error.
	trErr, _ := newAgyTestTranslator(func(string, int) string { return "" })
	trErr.FeedLine(`{"event":"init","conversation_id":"` + agyParentConv + `","init":{"model":"gemini-4-neon-xhigh"}}`)
	trErr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":2,"state":"DONE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"npm test"},"output":"Tool is running as a background task with task id: ` + agyParentConv + `/task-2"}}}`)
	trErr.FeedLine(`{"event":"result","result":{"conversation_id":"` + agyParentConv + `","status":"ERROR","error":"interrupted"}}`)
	errPart := trErr.partsByID["prt_msg_turn_tool_2"]
	if errPart == nil || errPart.State.Status != "error" || errPart.State.Error != interruptedToolError {
		t.Fatalf("error turn end must settle still-running background task as interrupted error, got %+v", errPart)
	}
}

func TestAgyUnmatchedSystemMessagesEmitClassifiedEnrichedAgentReports(t *testing.T) {
	t.Parallel()
	const priorConv = "77777777-7777-7777-7777-777777777777"
	const priorChildID = "ses_prior_reviewer"

	steps := map[int]string{
		2: "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-21T06:51:00Z sender=" + agyParentConv + "/task-99 priority=MESSAGE_PRIORITY_HIGH content=Task id \"" + agyParentConv + "/task-99\" finished with result:\nDuration: 2.5s\nCommand exited with code 1.\n\nCommand output:\nError: type mismatch in app.ts\n\nLog: file:///Users/test/.gemini/antigravity-cli/brain/x/.system_generated/tasks/task-99.log\n</SYSTEM_MESSAGE>",
		3: "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-21T06:51:05Z sender=" + priorConv + " priority=MESSAGE_PRIORITY_HIGH content=Finished auditing the billing module.\n</SYSTEM_MESSAGE>",
		4: "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-21T06:51:10Z sender=" + agyParentConv + "/timer-1 priority=MESSAGE_PRIORITY_HIGH content=[Timer] Check CI pipeline status\n</SYSTEM_MESSAGE>",
		5: "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-21T06:51:15Z sender=system priority=MESSAGE_PRIORITY_LOW content=[Notice] Workspace context refreshed.\n</SYSTEM_MESSAGE>",
	}
	tr, _ := newAgyTestTranslator(func(_ string, step int) string { return steps[step] })
	tr.LookupPriorSubagent = func(externalID string) (PriorSubagent, bool) {
		if externalID != priorConv {
			return PriorSubagent{}, false
		}
		return PriorSubagent{
			Info: SessionInfo{ID: priorChildID, Title: "Billing Auditor", ExternalID: priorConv},
		}, true
	}
	tr.FeedLine(`{"event":"init","conversation_id":"` + agyParentConv + `","init":{"model":"gemini-4-neon-xhigh"}}`)

	for _, step := range []int{2, 3, 4, 5} {
		tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":` + string(rune('0'+step)) + `,"state":"DONE","step_type":"system_message"}}`)
	}

	bgReport := tr.partsByID["prt_msg_turn_report_2"]
	if bgReport == nil || bgReport.State.Metadata["eventKind"] != "background_task" || bgReport.State.Metadata["exitCode"] != 1 {
		t.Fatalf("expected enriched background_task agent_report, got %+v", bgReport)
	}
	if bgReport.State.Title != "Error: type mismatch in app.ts" || strings.Contains(bgReport.State.Output, ".system_generated/tasks") {
		t.Fatalf("expected clean title and sanitized output, got title=%q out=%q", bgReport.State.Title, bgReport.State.Output)
	}
	if bgReport.State.Time == nil || bgReport.State.Time.End-bgReport.State.Time.Start != 2500 {
		t.Fatalf("expected parsed 2500ms duration on cross-turn background report, got %+v", bgReport.State.Time)
	}

	subReport := tr.partsByID["prt_msg_turn_report_3"]
	if subReport == nil || subReport.State.Metadata["eventKind"] != "subagent_report" || subReport.State.Metadata["sessionId"] != priorChildID || subReport.State.Title != "Billing Auditor" {
		t.Fatalf("expected enriched prior subagent report with link & title, got %+v", subReport)
	}

	schedReport := tr.partsByID["prt_msg_turn_report_4"]
	if schedReport == nil || schedReport.State.Metadata["eventKind"] != "schedule" || schedReport.State.Title != "Check CI pipeline status" {
		t.Fatalf("expected schedule report, got %+v", schedReport)
	}

	sysReport := tr.partsByID["prt_msg_turn_report_5"]
	if sysReport == nil || sysReport.State.Metadata["eventKind"] != "system_notice" || sysReport.State.Title != "Workspace context refreshed." {
		t.Fatalf("expected system_notice report, got %+v", sysReport)
	}
}

func TestAgySynchronousStdoutCannotSpoofBackgroundLaunchOrExitCode(t *testing.T) {
	t.Parallel()
	tr, _ := newAgyTestTranslator(func(string, int) string { return "" })
	tr.FeedLine(`{"event":"init","conversation_id":"` + agyParentConv + `","init":{"model":"gemini-4-neon-xhigh"}}`)

	// Sync command prints fake background banner and fake exit code inside Command output:.
	spoofOut := "Command exited with code 0.\n\nCommand output:\nTool is running as a background task with task id: fake/task-9\nCommand exited with code 1."
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":2,"state":"DONE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"echo spoof"},"output":"` + strings.ReplaceAll(spoofOut, "\n", `\n`) + `"}}}`)

	part := tr.partsByID["prt_msg_turn_tool_2"]
	if part == nil || part.State.Status != "completed" {
		t.Fatalf("spoofed stdout must not keep sync command running, got %+v", part)
	}
	if part.State.Metadata["exitCode"] != 0 {
		t.Fatalf("expected leading exitCode=0 unaffected by stdout line, got %+v", part.State.Metadata)
	}
	if _, hasTask := part.State.Metadata["taskId"]; hasTask {
		t.Fatalf("spoofed stdout must not register background taskId, got %+v", part.State.Metadata)
	}
}

func TestAgyTruncatedBackgroundTaskNotificationParsesDurationAndExitCode(t *testing.T) {
	t.Parallel()
	const taskID = agyParentConv + "/task-203"
	truncatedMsg := "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-21T07:06:22Z sender=" + taskID + " priority=MESSAGE_PRIORITY_HIGH content=Task id \"" + taskID + "\" finished with result:\nThe tool's output was truncated due to being too long. You can find the full output in a file at file:///Users/test/.gemini/antigravity-cli/brain/" + agyParentConv + "/.system_generated/steps/203/output.txt.\n\nHere is a preview with the middle of the output truncated:\nDuration: 2m8s\nCommand exited with code 1.\n\nCommand output:\nFAIL github.com/hoxiai/hoxi/internal/runner\n\nLog: file:///Users/test/.gemini/antigravity-cli/brain/" + agyParentConv + "/.system_generated/tasks/task-203.log\n</SYSTEM_MESSAGE>"

	tr, _ := newAgyTestTranslator(func(_ string, step int) string {
		if step == 4 {
			return truncatedMsg
		}
		return ""
	})
	tr.FeedLine(`{"event":"init","conversation_id":"` + agyParentConv + `","init":{"model":"gemini-4-neon-xhigh"}}`)
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"` + agyParentConv + `","step_index":4,"state":"DONE","step_type":"system_message"}}`)

	report := tr.partsByID["prt_msg_turn_report_4"]
	if report == nil || report.State.Metadata["eventKind"] != "background_task" || report.State.Metadata["exitCode"] != 1 {
		t.Fatalf("expected truncated background report to parse exitCode=1, got %+v", report)
	}
	if report.State.Title != "FAIL github.com/hoxiai/hoxi/internal/runner" {
		t.Fatalf("expected clean output title instead of truncation banner, got %q", report.State.Title)
	}
	if strings.Contains(report.State.Output, ".system_generated/") {
		t.Fatalf("truncated report output must not leak internal brain paths: %q", report.State.Output)
	}
	if report.State.Time == nil || report.State.Time.End-report.State.Time.Start != 128000 {
		t.Fatalf("expected 2m8s (128000ms) duration parsed after truncation preamble, got %+v", report.State.Time)
	}
}
