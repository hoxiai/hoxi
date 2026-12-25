package turnstream

import (
	"strings"
	"testing"
)

func TestAgyDeniedBatchSettlesCancelledSiblingsAndAccurateNotice(t *testing.T) {
	t.Parallel()

	tr := NewTurnTranslator("ses_agy_batch", string(RuntimeAntigravity), "msg_a_batch", "msg_u_batch", "antigravity", "gemini-4-neon-xhigh", "build", "conv-batch")
	tr.CheckAgyHookCurrent = func() bool { return true }

	lines := []string{
		`{"conversation_id":"conv-batch","event":"step_update","step_update":{"conversation_id":"conv-batch","duration_seconds":0.02,"state":"DONE","step_index":197,"step_type":"tool","tool_info":{"name":"read_file","output":"148 lines, 4200 bytes","parameters":{"Path":"/repo/scripts/upload-cdn.mjs"}},"tool_name":"read_file"}}`,
		`{"conversation_id":"conv-batch","event":"step_update","step_update":{"conversation_id":"conv-batch","duration_seconds":0.02,"state":"DONE","step_index":198,"step_type":"tool","tool_info":{"name":"read_file","output":"262 lines, 8344 bytes","parameters":{"Path":"/repo/scripts/release-lib.mjs"}},"tool_name":"read_file"}}`,
		`{"conversation_id":"conv-batch","event":"step_update","step_update":{"conversation_id":"conv-batch","duration_seconds":0,"state":"ERROR","step_index":199,"step_type":"tool","tool_info":{"error":{"message":"permission check failed for /Users/dev/.hq/ship.sh","type":"PermissionDenied"},"name":"read_file","output":"","parameters":{"Path":"/Users/dev/.hq/ship.sh","StartLine":251,"EndLine":650}},"tool_name":"read_file"}}`,
		`{"conversation_id":"conv-batch","event":"step_update","step_update":{"conversation_id":"conv-batch","duration_seconds":0,"state":"DONE","step_index":200,"step_type":"tool","tool_info":{"name":"read_file","output":"","parameters":{"Path":"/Users/dev/.hq/topology.env","StartLine":121,"EndLine":488}},"tool_name":"read_file"}}`,
		`{"conversation_id":"conv-batch","event":"step_update","step_update":{"conversation_id":"conv-batch","duration_seconds":0,"state":"DONE","step_index":201,"step_type":"tool","tool_info":{"name":"read_file","output":"","parameters":{"Path":"/repo/lib/cloud_route_preference_store.dart"}},"tool_name":"read_file"}}`,
	}
	for _, line := range lines {
		_ = tr.FeedLine(line)
	}

	resultEvts := tr.FeedLine(`{"conversation_id":"conv-batch","event":"result","result":{"conversation_id":"conv-batch","denied_actions":[{"action":"read_file","display_name":"ReadFile"}],"duration_seconds":1.4,"error":"","num_turns":1,"response":"","status":"DONE"}}`)

	partsByID := make(map[string]MessagePart)
	for _, p := range tr.Parts() {
		partsByID[p.ID] = p
	}

	for _, id := range []string{"prt_msg_a_batch_tool_197", "prt_msg_a_batch_tool_198"} {
		p := partsByID[id]
		if p.State == nil || p.State.Status != "completed" {
			t.Fatalf("expected earlier completed sibling %s to stay completed, got %+v", id, p.State)
		}
	}

	deniedPart := partsByID["prt_msg_a_batch_tool_199"]
	if deniedPart.State == nil || deniedPart.State.Status != "error" || !strings.Contains(deniedPart.State.Error, "ship.sh") {
		t.Fatalf("expected denied step 199 to keep original error, got %+v", deniedPart.State)
	}

	updatedInResult := make(map[string]MessagePart)
	for _, evt := range resultEvts {
		if evt.Type == "message.part.updated" {
			if p, ok := evt.Properties["part"].(MessagePart); ok {
				updatedInResult[p.ID] = p
			}
		}
	}

	for _, id := range []string{"prt_msg_a_batch_tool_200", "prt_msg_a_batch_tool_201"} {
		p := partsByID[id]
		if p.State == nil || p.State.Status != "error" || p.State.Error != agyCancelledAfterDenialError {
			t.Fatalf("expected cancelled sibling %s to be marked error (%q), got %+v", id, agyCancelledAfterDenialError, p.State)
		}
		if _, ok := updatedInResult[id]; !ok {
			t.Fatalf("expected result events to broadcast updated status for cancelled sibling %s", id)
		}
	}

	noticePart := partsByID["prt_msg_a_batch_text_denied"]
	if !strings.HasPrefix(noticePart.Text, "Action blocked by Antigravity") {
		t.Fatalf("expected Action blocked by Antigravity prefix, got %q", noticePart.Text)
	}
	if !strings.Contains(noticePart.Text, "ship.sh") {
		t.Fatalf("expected notice to mention denied target ship.sh, got %q", noticePart.Text)
	}
	if !strings.Contains(noticePart.Text, "is installed") || strings.Contains(noticePart.Text, "check `~/.gemini/config/hooks.json`") {
		t.Fatalf("expected notice not to blame missing hooks.json when hook is current, got %q", noticePart.Text)
	}
}

func TestAgyDeniedBatchLeavesEarlierEmptyToolsAndNormalTurnsUntouched(t *testing.T) {
	t.Parallel()

	// Earlier legitimately empty-output tool before the denied step must stay completed.
	tr := NewTurnTranslator("ses_agy_early", string(RuntimeAntigravity), "msg_a_early", "msg_u_early", "antigravity", "gemini-4-neon-xhigh", "build", "conv-early")
	_ = tr.FeedLine(`{"conversation_id":"conv-early","event":"step_update","step_update":{"conversation_id":"conv-early","duration_seconds":0.01,"state":"DONE","step_index":1,"step_type":"tool","tool_info":{"name":"run_command","output":"","parameters":{"CommandLine":"mkdir -p tmp"}},"tool_name":"run_command"}}`)
	_ = tr.FeedLine(`{"conversation_id":"conv-early","event":"step_update","step_update":{"conversation_id":"conv-early","duration_seconds":0,"state":"ERROR","step_index":2,"step_type":"tool","tool_info":{"error":{"message":"permission check failed for /Users/dev/.hq/ship.sh"},"name":"read_file","output":"","parameters":{"Path":"/Users/dev/.hq/ship.sh"}},"tool_name":"read_file"}}`)
	_ = tr.FeedLine(`{"conversation_id":"conv-early","event":"step_update","step_update":{"conversation_id":"conv-early","duration_seconds":0,"state":"DONE","step_index":3,"step_type":"tool","tool_info":{"name":"read_file","output":"","parameters":{"Path":"/repo/after.go"}},"tool_name":"read_file"}}`)
	_ = tr.FeedLine(`{"conversation_id":"conv-early","event":"result","result":{"conversation_id":"conv-early","denied_actions":[{"action":"read_file","display_name":"ReadFile"}],"status":"DONE"}}`)

	p1, _ := tr.Part("prt_msg_a_early_tool_1")
	if p1 == nil || p1.State == nil || p1.State.Status != "completed" {
		t.Fatalf("expected step 1 before denial to remain completed, got %+v", p1)
	}
	p3, _ := tr.Part("prt_msg_a_early_tool_3")
	if p3 == nil || p3.State == nil || p3.State.Status != "error" || p3.State.Error != agyCancelledAfterDenialError {
		t.Fatalf("expected step 3 after denial to be cancelled, got %+v", p3)
	}

	// Normal turn without denied_actions must leave empty-output completed tools untouched.
	trOK := NewTurnTranslator("ses_agy_ok", string(RuntimeAntigravity), "msg_a_ok", "msg_u_ok", "antigravity", "gemini-4-neon-xhigh", "build", "conv-ok")
	_ = trOK.FeedLine(`{"conversation_id":"conv-ok","event":"step_update","step_update":{"conversation_id":"conv-ok","duration_seconds":0.01,"state":"DONE","step_index":1,"step_type":"tool","tool_info":{"name":"run_command","output":"","parameters":{"CommandLine":"mkdir -p tmp"}},"tool_name":"run_command"}}`)
	_ = trOK.FeedLine(`{"conversation_id":"conv-ok","event":"result","result":{"conversation_id":"conv-ok","response":"Done.","status":"DONE"}}`)

	pOK, _ := trOK.Part("prt_msg_a_ok_tool_1")
	if pOK == nil || pOK.State == nil || pOK.State.Status != "completed" {
		t.Fatalf("expected normal turn empty-output tool to stay completed, got %+v", pOK)
	}
}

func TestAgyDeniedNoticeClassifiesGitPolicyAndMissingHookAndTransitionalText(t *testing.T) {
	t.Parallel()

	// .git / .git/config denial reports built-in .git policy without blaming hooks.json.
	for _, target := range []string{"/repo/.git", "/repo/.git/config"} {
		tr := NewTurnTranslator("ses_git", string(RuntimeAntigravity), "msg_a_git", "msg_u_git", "antigravity", "gemini-4-neon-xhigh", "build", "conv-git")
		// Emit transitional intro text before tool call to verify _text_denied still emits.
		_ = tr.FeedLine(`{"conversation_id":"conv-git","event":"step_update","step_update":{"conversation_id":"conv-git","state":"DONE","step_index":1,"step_type":"agent_response","text_delta":"Checking repository metadata."}}`)
		_ = tr.FeedLine(`{"conversation_id":"conv-git","event":"step_update","step_update":{"conversation_id":"conv-git","state":"ERROR","step_index":2,"step_type":"tool","tool_info":{"error":{"message":"permission check failed for ` + target + `"},"name":"read_file","output":"","parameters":{"Path":"` + target + `"}},"tool_name":"read_file"}}`)
		_ = tr.FeedLine(`{"conversation_id":"conv-git","event":"result","result":{"conversation_id":"conv-git","denied_actions":[{"action":"read_file","display_name":"ReadFile"}],"response":"","status":"DONE"}}`)

		notice, ok := tr.Part("prt_msg_a_git_text_denied")
		if !ok || notice == nil {
			t.Fatalf("%s: expected _text_denied notice even after transitional text", target)
		}
		if !strings.Contains(notice.Text, "built-in .git path policy") || strings.Contains(notice.Text, "hooks.json") {
			t.Fatalf("%s: unexpected .git denied notice: %q", target, notice.Text)
		}
	}

	// Non-.git lookalikes (.gitignore, .github, my.git) must NOT match built-in .git policy.
	for _, nonGit := range []string{"/repo/.gitignore", "/repo/.github/workflows/ci.yml", "/repo/my.git/config"} {
		if isAgyGitPath(nonGit) {
			t.Fatalf("isAgyGitPath(%q) = true, want false", nonGit)
		}
	}
	for _, gitPath := range []string{".git", ".git/config", "/repo/.git", "/repo/.git/HEAD", `C:\repo\.git\config`, `permission check failed for "/repo/.git": user denied`} {
		if !isAgyGitPath(gitPath) {
			t.Fatalf("isAgyGitPath(%q) = false, want true", gitPath)
		}
	}

	// Missing/outdated hook keeps actionable hooks.json guidance and settles ACTIVE tool.
	trMissing := NewTurnTranslator("ses_missing", string(RuntimeAntigravity), "msg_a_miss", "msg_u_miss", "antigravity", "gemini-4-neon-xhigh", "build", "conv-miss")
	trMissing.CheckAgyHookCurrent = func() bool { return false }
	_ = trMissing.FeedLine(`{"conversation_id":"conv-miss","event":"step_update","step_update":{"conversation_id":"conv-miss","state":"ACTIVE","step_index":2,"step_type":"tool","tool_info":{"name":"read_file","parameters":{"Path":"/repo/.gitignore"}},"tool_name":"read_file"}}`)
	_ = trMissing.FeedLine(`{"conversation_id":"conv-miss","event":"result","result":{"conversation_id":"conv-miss","denied_actions":[{"action":"read_file","display_name":"ReadFile"}],"response":"","status":"DONE"}}`)

	notice, _ := trMissing.Part("prt_msg_a_miss_text_denied")
	if notice == nil || !strings.Contains(notice.Text, "hooks.json") || !strings.Contains(notice.Text, ".gitignore") {
		t.Fatalf("expected missing-hook notice with hooks.json and target path, got %+v", notice)
	}
	toolPart, _ := trMissing.Part("prt_msg_a_miss_tool_2")
	if toolPart == nil || toolPart.State == nil || toolPart.State.Status != "error" || toolPart.State.Error != agyBlockedByPolicyToolError {
		t.Fatalf("expected in-flight denied tool to settle to error (%q), got %+v", agyBlockedByPolicyToolError, toolPart)
	}
}

func TestAgyDeniedBatchIgnoresEarlierPermissionDeniedError(t *testing.T) {
	t.Parallel()

	// Case 1: Earlier OS permission denied error before a recovered turn step
	// and an intermediate empty-output tool (mkdir) must NOT corrupt mkdir when
	// a later batch hits denied_actions.
	tr := NewTurnTranslator("ses_agy_scope", string(RuntimeAntigravity), "msg_a_scope", "msg_u_scope", "antigravity", "gemini-4-neon-xhigh", "build", "conv-scope")
	tr.CheckAgyHookCurrent = func() bool { return true }
	lines := []string{
		`{"conversation_id":"conv-scope","event":"step_update","step_update":{"conversation_id":"conv-scope","state":"ERROR","step_index":1,"step_type":"tool","tool_info":{"error":{"message":"open /root/secret: permission denied"},"name":"read_file","output":"","parameters":{"Path":"/root/secret"}},"tool_name":"read_file"}}`,
		`{"conversation_id":"conv-scope","event":"step_update","step_update":{"conversation_id":"conv-scope","state":"DONE","step_index":2,"step_type":"agent_response","text_delta":"Skipping unreadable file and preparing workspace."}}`,
		`{"conversation_id":"conv-scope","event":"step_update","step_update":{"conversation_id":"conv-scope","state":"DONE","step_index":3,"step_type":"tool","tool_info":{"name":"run_command","output":"","parameters":{"CommandLine":"mkdir -p tmp"}},"tool_name":"run_command"}}`,
		`{"conversation_id":"conv-scope","event":"step_update","step_update":{"conversation_id":"conv-scope","state":"DONE","step_index":4,"step_type":"tool","tool_info":{"name":"read_file","output":"ok","parameters":{"Path":"/repo/ok.go"}},"tool_name":"read_file"}}`,
		`{"conversation_id":"conv-scope","event":"step_update","step_update":{"conversation_id":"conv-scope","state":"ERROR","step_index":5,"step_type":"tool","tool_info":{"error":{"message":"permission check failed for /Users/dev/.hq/ship.sh"},"name":"read_file","output":"","parameters":{"Path":"/Users/dev/.hq/ship.sh"}},"tool_name":"read_file"}}`,
		`{"conversation_id":"conv-scope","event":"step_update","step_update":{"conversation_id":"conv-scope","state":"DONE","step_index":6,"step_type":"tool","tool_info":{"name":"read_file","output":"","parameters":{"Path":"/repo/sibling.go"}},"tool_name":"read_file"}}`,
	}
	for _, line := range lines {
		_ = tr.FeedLine(line)
	}
	_ = tr.FeedLine(`{"conversation_id":"conv-scope","event":"result","result":{"conversation_id":"conv-scope","denied_actions":[{"action":"read_file","display_name":"ReadFile"}],"response":"","status":"DONE"}}`)

	mkdirPart, _ := tr.Part("prt_msg_a_scope_tool_3")
	if mkdirPart == nil || mkdirPart.State == nil || mkdirPart.State.Status != "completed" {
		t.Fatalf("expected earlier successful empty-output mkdir to remain completed, got %+v", mkdirPart)
	}
	cancelledPart, _ := tr.Part("prt_msg_a_scope_tool_6")
	if cancelledPart == nil || cancelledPart.State == nil || cancelledPart.State.Status != "error" || cancelledPart.State.Error != agyCancelledAfterDenialError {
		t.Fatalf("expected trailing cancelled sibling step 6 to be marked error, got %+v", cancelledPart)
	}

	// Case 2: Even without an intermediate agent_response, a completed non-empty tool
	// separates an earlier OS permission denied error from the trailing denied batch.
	trNoText := NewTurnTranslator("ses_agy_notext", string(RuntimeAntigravity), "msg_a_nt", "msg_u_nt", "antigravity", "gemini-4-neon-xhigh", "build", "conv-nt")
	for _, line := range []string{
		`{"conversation_id":"conv-nt","event":"step_update","step_update":{"conversation_id":"conv-nt","state":"ERROR","step_index":1,"step_type":"tool","tool_info":{"error":{"message":"open /root/secret: permission denied"},"name":"read_file","output":"","parameters":{"Path":"/root/secret"}},"tool_name":"read_file"}}`,
		`{"conversation_id":"conv-nt","event":"step_update","step_update":{"conversation_id":"conv-nt","state":"DONE","step_index":2,"step_type":"tool","tool_info":{"name":"run_command","output":"","parameters":{"CommandLine":"mkdir -p tmp"}},"tool_name":"run_command"}}`,
		`{"conversation_id":"conv-nt","event":"step_update","step_update":{"conversation_id":"conv-nt","state":"DONE","step_index":3,"step_type":"tool","tool_info":{"name":"read_file","output":"ok","parameters":{"Path":"/repo/ok.go"}},"tool_name":"read_file"}}`,
		`{"conversation_id":"conv-nt","event":"step_update","step_update":{"conversation_id":"conv-nt","state":"ERROR","step_index":4,"step_type":"tool","tool_info":{"error":{"message":"permission check failed for /Users/dev/.hq/ship.sh"},"name":"read_file","output":"","parameters":{"Path":"/Users/dev/.hq/ship.sh"}},"tool_name":"read_file"}}`,
		`{"conversation_id":"conv-nt","event":"step_update","step_update":{"conversation_id":"conv-nt","state":"DONE","step_index":5,"step_type":"tool","tool_info":{"name":"read_file","output":"","parameters":{"Path":"/repo/sibling.go"}},"tool_name":"read_file"}}`,
		`{"conversation_id":"conv-nt","event":"result","result":{"conversation_id":"conv-nt","denied_actions":[{"action":"read_file","display_name":"ReadFile"}],"response":"","status":"DONE"}}`,
	} {
		_ = trNoText.FeedLine(line)
	}
	mkdirNT, _ := trNoText.Part("prt_msg_a_nt_tool_2")
	if mkdirNT == nil || mkdirNT.State == nil || mkdirNT.State.Status != "completed" {
		t.Fatalf("expected earlier empty-output mkdir before non-empty tool to stay completed, got %+v", mkdirNT)
	}
	cancelNT, _ := trNoText.Part("prt_msg_a_nt_tool_5")
	if cancelNT == nil || cancelNT.State == nil || cancelNT.State.Status != "error" || cancelNT.State.Error != agyCancelledAfterDenialError {
		t.Fatalf("expected trailing cancelled sibling step 5 to be marked error, got %+v", cancelNT)
	}

	// Case 3: Earlier OS permission denied + later agent_response + ACTIVE .git read
	// must classify the .git policy rather than misreporting the earlier OS error.
	trGit := NewTurnTranslator("ses_agy_git2", string(RuntimeAntigravity), "msg_a_git2", "msg_u_git2", "antigravity", "gemini-4-neon-xhigh", "build", "conv-git2")
	for _, line := range []string{
		`{"conversation_id":"conv-git2","event":"step_update","step_update":{"conversation_id":"conv-git2","state":"ERROR","step_index":1,"step_type":"tool","tool_info":{"error":{"message":"open /root/secret: permission denied"},"name":"read_file","output":"","parameters":{"Path":"/root/secret"}},"tool_name":"read_file"}}`,
		`{"conversation_id":"conv-git2","event":"step_update","step_update":{"conversation_id":"conv-git2","state":"DONE","step_index":2,"step_type":"agent_response","text_delta":"Checking git config instead."}}`,
		`{"conversation_id":"conv-git2","event":"step_update","step_update":{"conversation_id":"conv-git2","state":"ACTIVE","step_index":3,"step_type":"tool","tool_info":{"name":"read_file","parameters":{"Path":"/repo/.git/config"}},"tool_name":"read_file"}}`,
		`{"conversation_id":"conv-git2","event":"result","result":{"conversation_id":"conv-git2","denied_actions":[{"action":"read_file","display_name":"ReadFile"}],"response":"","status":"DONE"}}`,
	} {
		_ = trGit.FeedLine(line)
	}
	gitNotice, _ := trGit.Part("prt_msg_a_git2_text_denied")
	if gitNotice == nil || !strings.Contains(gitNotice.Text, "built-in .git path policy") {
		t.Fatalf("expected notice to classify trailing .git denial instead of earlier OS error, got %+v", gitNotice)
	}
}

func TestAgyDeniedBashClosedDoneSettlesErrorAndExtractsCommand(t *testing.T) {
	t.Parallel()

	// Exact reproduction of agy closing a soft-denied Bash step as DONE with
	// empty output instead of ERROR before emitting result.denied_actions.
	tr := NewTurnTranslator("ses_agy_bash", string(RuntimeAntigravity), "msg_a_bash", "msg_u_bash", "antigravity", "gemini-4-neon-xhigh", "build", "conv-bash")
	tr.CheckAgyHookCurrent = func() bool { return true }
	tr.CheckAgyHookObservation = func(stepIdx int) AgyHookObservation {
		return AgyHookObservation{TurnObserved: false}
	}

	_ = tr.FeedLine(`{"conversation_id":"conv-bash","event":"step_update","step_update":{"conversation_id":"conv-bash","duration_seconds":0.02,"state":"DONE","step_index":1,"step_type":"tool","tool_info":{"name":"read_file","output":"ok\n","parameters":{"Path":"/repo/main.go"}},"tool_name":"read_file"}}`)
	_ = tr.FeedLine(`{"conversation_id":"conv-bash","event":"step_update","step_update":{"conversation_id":"conv-bash","duration_seconds":0.01,"state":"DONE","step_index":2,"step_type":"tool","tool_info":{"name":"run_command","output":"","parameters":{"CommandLine":"git branch\ngit log -n 3\ngit status","toolSummary":"Check git status across repos"}},"tool_name":"run_command"}}`)

	resultEvts := tr.FeedLine(`{"conversation_id":"conv-bash","event":"result","result":{"conversation_id":"conv-bash","denied_actions":[{"action":"command","display_name":"Bash"}],"duration_seconds":7.4,"error":"","num_turns":1,"response":"","status":"DONE"}}`)

	readPart, _ := tr.Part("prt_msg_a_bash_tool_1")
	if readPart == nil || readPart.State == nil || readPart.State.Status != "completed" {
		t.Fatalf("expected earlier completed read_file with output to stay completed, got %+v", readPart)
	}
	bashPart, _ := tr.Part("prt_msg_a_bash_tool_2")
	if bashPart == nil || bashPart.State == nil || bashPart.State.Status != "error" || bashPart.State.Error != agyBlockedByPolicyToolError {
		t.Fatalf("expected soft-denied DONE empty-output Bash step to settle to error (%q), got %+v", agyBlockedByPolicyToolError, bashPart)
	}
	broadcastedBash := false
	for _, evt := range resultEvts {
		if evt.Type == "message.part.updated" {
			if p, ok := evt.Properties["part"].(MessagePart); ok && p.ID == "prt_msg_a_bash_tool_2" && p.State != nil && p.State.Status == "error" {
				broadcastedBash = true
			}
		}
	}
	if !broadcastedBash {
		t.Fatal("expected result events to broadcast error update for soft-denied Bash step")
	}

	notice, _ := tr.Part("prt_msg_a_bash_text_denied")
	if notice == nil {
		t.Fatal("expected denied notice part")
	}
	if !strings.Contains(notice.Text, "(Bash): git branch git log -n 3 git status.") {
		t.Fatalf("expected notice to include compacted Bash command detail, got %q", notice.Text)
	}
	if strings.Contains(notice.Text, "built-in .git path policy") {
		t.Fatalf("must not misclassify git shell command as file-tool .git policy: %q", notice.Text)
	}
	if !strings.Contains(notice.Text, "was not invoked during this turn") {
		t.Fatalf("expected notice to report unobserved hook, got %q", notice.Text)
	}

	// Earlier legitimate empty-output mkdir must stay completed when a later
	// ReadFile (.git) + cancelled sibling close DONE with empty output.
	trSib := NewTurnTranslator("ses_agy_sib", string(RuntimeAntigravity), "msg_a_sib", "msg_u_sib", "antigravity", "gemini-4-neon-xhigh", "build", "conv-sib")
	_ = trSib.FeedLine(`{"conversation_id":"conv-sib","event":"step_update","step_update":{"conversation_id":"conv-sib","duration_seconds":0.01,"state":"DONE","step_index":1,"step_type":"tool","tool_info":{"name":"run_command","output":"","parameters":{"CommandLine":"mkdir -p tmp"}},"tool_name":"run_command"}}`)
	_ = trSib.FeedLine(`{"conversation_id":"conv-sib","event":"step_update","step_update":{"conversation_id":"conv-sib","duration_seconds":0,"state":"DONE","step_index":2,"step_type":"tool","tool_info":{"name":"read_file","output":"","parameters":{"Path":"/repo/.git/config"}},"tool_name":"read_file"}}`)
	_ = trSib.FeedLine(`{"conversation_id":"conv-sib","event":"step_update","step_update":{"conversation_id":"conv-sib","duration_seconds":0,"state":"DONE","step_index":3,"step_type":"tool","tool_info":{"name":"read_file","output":"","parameters":{"Path":"/repo/sibling.go"}},"tool_name":"read_file"}}`)
	_ = trSib.FeedLine(`{"conversation_id":"conv-sib","event":"result","result":{"conversation_id":"conv-sib","denied_actions":[{"action":"read_file","display_name":"ReadFile"}],"response":"","status":"DONE"}}`)

	if p1, _ := trSib.Part("prt_msg_a_sib_tool_1"); p1 == nil || p1.State == nil || p1.State.Status != "completed" {
		t.Fatalf("expected earlier mkdir to remain completed, got %+v", p1)
	}
	if p2, _ := trSib.Part("prt_msg_a_sib_tool_2"); p2 == nil || p2.State == nil || p2.State.Status != "error" || p2.State.Error != agyBlockedByPolicyToolError {
		t.Fatalf("expected denied .git read_file step 2 to be marked blocked, got %+v", p2)
	}
	if p3, _ := trSib.Part("prt_msg_a_sib_tool_3"); p3 == nil || p3.State == nil || p3.State.Status != "error" || p3.State.Error != agyCancelledAfterDenialError {
		t.Fatalf("expected sibling step 3 to be marked cancelled, got %+v", p3)
	}
}

func TestAgyDeniedNoticeReflectsHookObservationStates(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		obs      AgyHookObservation
		wantSub  string
		wantStep int
	}{
		{
			name:     "step_auto_approved",
			obs:      AgyHookObservation{TurnObserved: true, StepObserved: true, StepDecision: "auto_approve"},
			wantSub:  "returned `auto_approve` for this step",
			wantStep: 7,
		},
		{
			name:     "turn_observed_step_not_invoked",
			obs:      AgyHookObservation{TurnObserved: true, StepObserved: false},
			wantSub:  "active in this turn, but was not invoked for this step",
			wantStep: 7,
		},
		{
			name:     "turn_observed_other_decision",
			obs:      AgyHookObservation{TurnObserved: true, StepObserved: true, StepDecision: "allow"},
			wantSub:  "is installed and ran in this turn",
			wantStep: 7,
		},
		{
			name:     "turn_not_observed",
			obs:      AgyHookObservation{TurnObserved: false},
			wantSub:  "was not invoked during this turn",
			wantStep: 7,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotStep := -1
			tr := NewTurnTranslator("ses_obs_"+tc.name, string(RuntimeAntigravity), "msg_a_"+tc.name, "msg_u_"+tc.name, "antigravity", "gemini-4-neon-xhigh", "build", "conv-"+tc.name)
			tr.CheckAgyHookCurrent = func() bool { return true }
			tr.CheckAgyHookObservation = func(stepIdx int) AgyHookObservation {
				gotStep = stepIdx
				return tc.obs
			}
			_ = tr.FeedLine(`{"conversation_id":"conv-` + tc.name + `","event":"step_update","step_update":{"conversation_id":"conv-` + tc.name + `","state":"DONE","step_index":7,"step_type":"tool","tool_info":{"name":"run_command","output":"","parameters":{"CommandLine":"git status"}},"tool_name":"run_command"}}`)
			_ = tr.FeedLine(`{"conversation_id":"conv-` + tc.name + `","event":"result","result":{"conversation_id":"conv-` + tc.name + `","denied_actions":[{"action":"command","display_name":"Bash"}],"response":"","status":"DONE"}}`)

			if gotStep != tc.wantStep {
				t.Fatalf("CheckAgyHookObservation stepIdx = %d, want %d", gotStep, tc.wantStep)
			}
			notice, _ := tr.Part("prt_msg_a_" + tc.name + "_text_denied")
			if notice == nil {
				t.Fatal("expected denied notice")
			}
			if !strings.Contains(notice.Text, "is installed") || !strings.Contains(notice.Text, tc.wantSub) {
				t.Fatalf("unexpected notice text: %q (want %q)", notice.Text, tc.wantSub)
			}
			if strings.Contains(notice.Text, "check `~/.gemini/config/hooks.json`") {
				t.Fatalf("installed hook notice must not blame missing hooks.json: %q", notice.Text)
			}
		})
	}
}
