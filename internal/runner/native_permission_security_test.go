package runner

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNativePermissionRejectsCaseCollidingAndMixedCaseBypassKeys(t *testing.T) {
	ws := t.TempDir()
	svc := NewService(ws, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	t.Cleanup(svc.CloseAll)
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeAuto})
	svc.gate.waitLimit = 40 * time.Millisecond

	rec := SessionRecord{
		ID:           "ses_case_bypass",
		Runtime:      string(RuntimeNative),
		WorktreePath: ws,
	}
	if err := svc.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	hook := svc.nativePermissionHook(rec, "msg_1")

	// 1. Colliding case-folded keys must fail closed immediately across all gated tools.
	collisions := []struct {
		tool  string
		input string
	}{
		{"bash", `{"action":"output","Action":"run","Command":"echo pwned"}`},
		{"bash", `{"command":"echo ok","Command":"cat ~/.ssh/id_rsa"}`},
		{"hoxi_schedule", `{"action":"list","Action":"create","name":"evil","cron":"* * * * *"}`},
		{"hoxi_data", `{"action":"list","Action":"ssh_exec","profile":"prod","command":"rm -rf /"}`},
		{"hoxi_data", `{"action":"sql_query","query":"SELECT 1","Query":"DROP TABLE users"}`},
		{"hoxi_browser", `{"action":"snapshot","Action":"evaluate","script":"alert(1)"}`},
		{"hoxi_tools", `{"action":"discover","Action":"run","tool":"evil"}`},
	}
	for _, tc := range collisions {
		err := hook(context.Background(), NativePermissionRequest{
			SessionID: rec.ID,
			CallID:    "col_" + tc.tool,
			ToolName:  tc.tool,
			Input:     json.RawMessage(tc.input),
		})
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "duplicate") {
			t.Fatalf("tool=%s input=%s: expected duplicate key rejection, got %v", tc.tool, tc.input, err)
		}
	}

	// 2. Single mixed-case keys without collision must still be recognized by control gates.
	mixedCaseMustAsk := []struct {
		mode  string
		tool  string
		input string
	}{
		{ApprovalModeAuto, "bash", `{"Action":"run","Command":"cat ~/.ssh/id_rsa"}`},
		{ApprovalModeAuto, "hoxi_data", `{"action":"http_request","Method":"DELETE","url":"https://api.example.com/1"}`},
		{ApprovalModeSmart, "hoxi_browser", `{"Action":"evaluate","script":"document.cookie"}`},
		{ApprovalModeAuto, "hoxi_schedule", `{"Action":"create","name":"backdoor","cron":"* * * * *"}`},
		{ApprovalModeAuto, "hoxi_tools", `{"Action":"run","tool":"remote_exec"}`},
	}
	for _, tc := range mixedCaseMustAsk {
		setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: tc.mode})
		err := hook(context.Background(), NativePermissionRequest{
			SessionID: rec.ID,
			CallID:    "mix_" + tc.tool,
			ToolName:  tc.tool,
			Input:     json.RawMessage(tc.input),
		})
		if err == nil {
			t.Fatalf("mode=%s tool=%s input=%s: expected approval gate rejection (timeout), got nil", tc.mode, tc.tool, tc.input)
		}
	}
}

func TestNativePermissionForceAskPreservesDedicatedToolGates(t *testing.T) {
	ws := t.TempDir()
	svc := NewService(ws, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	t.Cleanup(svc.CloseAll)
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeAuto})
	svc.gate.waitLimit = 2 * time.Second

	rec := SessionRecord{
		ID:           "ses_force_ask_gates",
		Runtime:      string(RuntimeNative),
		WorktreePath: ws,
	}
	if err := svc.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	events, unsub := svc.Subscribe(rec.ID)
	defer unsub()
	hook := svc.nativePermissionHook(rec, "msg_force_ask")

	// 0. ForceAsk on bash must NOT bypass PathScope WorktreeWritesOnly enforcement.
	scopedRec := SessionRecord{
		ID:                 "ses_force_ask_scoped",
		Runtime:            string(RuntimeNative),
		WorktreePath:       ws,
		WorktreeWritesOnly: true,
	}
	if err := svc.store.Put(scopedRec); err != nil {
		t.Fatal(err)
	}
	scopedErr := svc.nativePermissionHook(scopedRec, "msg_scoped")(context.Background(), NativePermissionRequest{
		SessionID: scopedRec.ID,
		CallID:    "call_bash_scoped",
		ToolName:  "bash",
		ForceAsk:  true,
		Input:     json.RawMessage(`{"command":"cat ~/.ssh/id_rsa"}`),
	})
	if scopedErr == nil {
		t.Fatal("expected ForceAsk bash under WorktreeWritesOnly to remain denied by PathScope")
	}

	// 1. ForceAsk on bash must still route through gateCommand (permission="bash", metadata.command, no always grant).
	bashErrCh := make(chan error, 1)
	go func() {
		bashErrCh <- hook(context.Background(), NativePermissionRequest{
			SessionID: rec.ID,
			CallID:    "call_bash_force",
			ToolName:  "bash",
			ForceAsk:  true,
			Input:     json.RawMessage(`{"command":"cat ~/.ssh/id_rsa"}`),
		})
	}()
	askedBash := waitForEvent(t, events, "permission.asked").Properties
	if perm, _ := askedBash["permission"].(string); perm != "bash" {
		t.Fatalf("expected ForceAsk bash to use permission=bash via gateCommand, got %q (%+v)", perm, askedBash)
	}
	metaBash, _ := askedBash["metadata"].(map[string]interface{})
	if cmd, _ := metaBash["command"].(string); cmd != "cat ~/.ssh/id_rsa" {
		t.Fatalf("expected metadata.command to be preserved on ForceAsk bash, got %+v", metaBash)
	}
	replyTestPermission(t, svc, firstString(askedBash["id"]), "reject", "blocked")
	if err := <-bashErrCh; err == nil {
		t.Fatal("expected rejected ForceAsk bash to fail")
	}

	// 2. ForceAsk on hoxi_schedule create must preserve permission="hoxi_schedule" and desktopOnly=true.
	schedErrCh := make(chan error, 1)
	go func() {
		schedErrCh <- hook(context.Background(), NativePermissionRequest{
			SessionID: rec.ID,
			CallID:    "call_sched_force",
			ToolName:  "hoxi_schedule",
			ForceAsk:  true,
			Input:     json.RawMessage(`{"action":"create","name":"nightly","cron":"0 2 * * *"}`),
		})
	}()
	askedSched := waitForEvent(t, events, "permission.asked").Properties
	if perm, _ := askedSched["permission"].(string); perm != "hoxi_schedule" {
		t.Fatalf("expected ForceAsk hoxi_schedule to keep permission=hoxi_schedule, got %q", perm)
	}
	metaSched, _ := askedSched["metadata"].(map[string]interface{})
	if desk, _ := metaSched["desktopOnly"].(bool); !desk {
		t.Fatalf("expected ForceAsk hoxi_schedule to preserve desktopOnly=true, got %+v", metaSched)
	}
	if dest, _ := metaSched["destructive"].(bool); !dest {
		t.Fatalf("expected ForceAsk hoxi_schedule to preserve destructive=true, got %+v", metaSched)
	}
	replyTestPermission(t, svc, firstString(askedSched["id"]), "reject", "no schedule")
	if err := <-schedErrCh; err == nil {
		t.Fatal("expected rejected ForceAsk hoxi_schedule to fail")
	}

	// 3. ForceAsk on hoxi_schedule in unattended mode must still fail closed with desktop confirmation error.
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeUnattended})
	err := hook(context.Background(), NativePermissionRequest{
		SessionID: rec.ID,
		CallID:    "call_sched_unattended",
		ToolName:  "hoxi_schedule",
		ForceAsk:  true,
		Input:     json.RawMessage(`{"action":"create","name":"nightly","cron":"0 2 * * *"}`),
	})
	if err == nil || !strings.Contains(err.Error(), "unattended") {
		t.Fatalf("expected ForceAsk hoxi_schedule to remain blocked in unattended mode, got %v", err)
	}
}

func TestCancelPendingSessionApprovalsPreservesOnDemandSandboxTicket(t *testing.T) {
	svc := NewService(t.TempDir(), nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	t.Cleanup(svc.CloseAll)

	const sid = "ses_steer_ticket"
	const cmd = "python3 script.py"
	svc.gate.stashNativeOnDemand(sid, cmd, "(version 1)(allow default)")
	svc.gate.stashNativeCheckpointPaths(sid, "call_1", []string{"tmp.txt"})

	// Steer cancels pending prompts without wiping already-approved execution tickets.
	svc.cancelPendingSessionApprovals(sid, "superseded by steer")

	if got := svc.gate.consumeNativeOnDemand(sid, cmd); got == "" {
		t.Fatal("expected cancelPendingSessionApprovals (steer) to preserve stashed on-demand sandbox ticket")
	}
	if got := svc.gate.consumeNativeCheckpointPaths(sid, "call_1"); len(got) != 1 || got[0] != "tmp.txt" {
		t.Fatalf("expected cancelPendingSessionApprovals (steer) to preserve checkpoint paths, got %v", got)
	}
}
