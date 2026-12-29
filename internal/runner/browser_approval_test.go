package runner

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHoxiBrowserFineGrainedApprovalGrading(t *testing.T) {
	ws := t.TempDir()
	svc := NewService(ws, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	t.Cleanup(svc.CloseAll)
	svc.gate.waitLimit = 2 * time.Second

	rec := SessionRecord{
		ID:           "ses_browser_grading",
		Runtime:      string(RuntimeNative),
		WorktreePath: ws,
	}
	if err := svc.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	events, unsub := svc.Subscribe(rec.ID)
	defer unsub()
	hook := svc.nativePermissionHook(rec, "msg_br_1")

	// 1. Low-side-effect viewport browsing (scroll, hover, tab_select) skips prompt in smart/auto,
	//    but still asks in manual mode.
	for _, mode := range []string{ApprovalModeSmart, ApprovalModeAuto} {
		setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: mode})
		for _, raw := range []string{
			`{"action":"scroll","deltaY":400}`,
			`{"action":"hover","selector":"@e2"}`,
			`{"action":"tab_select","tabID":"tab_1"}`,
		} {
			if err := hook(context.Background(), NativePermissionRequest{
				SessionID: rec.ID,
				CallID:    "browse_" + mode,
				ToolName:  "hoxi_browser",
				Input:     json.RawMessage(raw),
			}); err != nil {
				t.Fatalf("mode=%s input=%s: expected auto-allow, got %v", mode, raw, err)
			}
		}
	}

	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeManual})
	svc.gate.waitLimit = 40 * time.Millisecond
	if err := hook(context.Background(), NativePermissionRequest{
		SessionID: rec.ID,
		CallID:    "scroll_manual",
		ToolName:  "hoxi_browser",
		Input:     json.RawMessage(`{"action":"scroll","deltaY":200}`),
	}); err == nil {
		t.Fatal("manual mode must still prompt for scroll")
	}
	// Drain the timed-out scroll_manual permission events so subsequent waits see fresh asks.
	drainEvents := func() {
		for {
			select {
			case <-events:
			default:
				return
			}
		}
	}
	drainEvents()

	// 2. Granting "always" on a page interaction (click) allows subsequent page interactions
	//    (type/navigate) via tool:hoxi_browser:interact, while evaluate and upload STILL ask.
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeSmart})
	svc.gate.waitLimit = 2 * time.Second

	clickErrCh := make(chan error, 1)
	go func() {
		clickErrCh <- hook(context.Background(), NativePermissionRequest{
			SessionID: rec.ID,
			CallID:    "call_click_1",
			ToolName:  "hoxi_browser",
			Input:     json.RawMessage(`{"action":"click","selector":"@e1"}`),
		})
	}()
	askedClick := waitForEvent(t, events, "permission.asked").Properties
	replyTestPermission(t, svc, firstString(askedClick["id"]), "always", "")
	if err := <-clickErrCh; err != nil {
		t.Fatalf("approved click failed: %v", err)
	}

	// Next different page interaction should reuse the interact grant without prompting.
	if err := hook(context.Background(), NativePermissionRequest{
		SessionID: rec.ID,
		CallID:    "call_type_2",
		ToolName:  "hoxi_browser",
		Input:     json.RawMessage(`{"action":"type","selector":"@e2","text":"hello"}`),
	}); err != nil {
		t.Fatalf("expected second page interaction to reuse interact grant, got %v", err)
	}

	// evaluate has its own grant group and MUST still ask.
	svc.gate.waitLimit = 50 * time.Millisecond
	if err := hook(context.Background(), NativePermissionRequest{
		SessionID: rec.ID,
		CallID:    "call_eval_1",
		ToolName:  "hoxi_browser",
		Input:     json.RawMessage(`{"action":"evaluate","text":"document.cookie"}`),
	}); err == nil {
		t.Fatal("evaluate must NOT be covered by hoxi_browser:interact grant")
	}
	drainEvents()

	// 3. upload ALWAYS asks explicitly (even in auto/trusted), rejects "always" reply,
	//    accepts "once", and is denied in unattended mode.
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeTrusted})
	svc.gate.waitLimit = 2 * time.Second
	uploadAlwaysCh := make(chan error, 1)
	go func() {
		uploadAlwaysCh <- hook(context.Background(), NativePermissionRequest{
			SessionID: rec.ID,
			CallID:    "call_upload_always",
			ToolName:  "hoxi_browser",
			Input:     json.RawMessage(`{"action":"upload","selector":"@e4","files":["docs/report.pdf"]}`),
		})
	}()
	askedUpload := waitForEvent(t, events, "permission.asked").Properties
	if alwaysList := stringList(askedUpload["always"]); len(alwaysList) != 0 {
		t.Fatalf("upload permission must not offer always patterns, got %v", alwaysList)
	}
	metaUpload, _ := askedUpload["metadata"].(map[string]interface{})
	if desc, _ := metaUpload["description"].(string); !strings.Contains(desc, "upload docs/report.pdf") {
		t.Fatalf("expected upload summary in metadata.description, got %q", desc)
	}
	replyTestPermission(t, svc, firstString(askedUpload["id"]), "always", "")
	if err := <-uploadAlwaysCh; err == nil || !strings.Contains(err.Error(), "one-time") {
		t.Fatalf("expected upload to reject always grant, got %v", err)
	}

	uploadOnceCh := make(chan error, 1)
	go func() {
		uploadOnceCh <- hook(context.Background(), NativePermissionRequest{
			SessionID: rec.ID,
			CallID:    "call_upload_once",
			ToolName:  "hoxi_browser",
			Input:     json.RawMessage(`{"action":"upload","selector":"@e4","files":["docs/report.pdf"]}`),
		})
	}()
	askedUploadOnce := waitForEvent(t, events, "permission.asked").Properties
	replyTestPermission(t, svc, firstString(askedUploadOnce["id"]), "once", "")
	if err := <-uploadOnceCh; err != nil {
		t.Fatalf("expected upload once approval to succeed, got %v", err)
	}

	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeUnattended})
	if err := hook(context.Background(), NativePermissionRequest{
		SessionID: rec.ID,
		CallID:    "call_upload_unattended",
		ToolName:  "hoxi_browser",
		Input:     json.RawMessage(`{"action":"upload","files":["docs/report.pdf"]}`),
	}); err == nil {
		t.Fatal("upload must be denied in unattended mode")
	}

	// 4. Risk inspection marks secret, protected, and out-of-workspace upload targets as destructive.
	for _, tc := range []struct {
		files       []interface{}
		destructive bool
	}{
		{[]interface{}{"docs/report.pdf"}, false},
		{[]interface{}{".env"}, true},
		{[]interface{}{".git/config"}, true},
		{[]interface{}{"../outside.txt"}, true},
		{[]interface{}{"~/.ssh/id_rsa"}, true},
	} {
		_, _, gotDest, _ := svc.inspectHookToolRisk(rec.ID, "hoxi_browser", map[string]interface{}{
			"action": "upload",
			"files":  tc.files,
		})
		if gotDest != tc.destructive {
			t.Errorf("inspectHookToolRisk(upload %v) destructive = %v, want %v", tc.files, gotDest, tc.destructive)
		}
	}

	// 5. Summary formatting for new Wave 1/2 actions.
	if got := summarizeHookToolAction("hoxi_browser", map[string]interface{}{"action": "drag", "selector": "@e1", "targetSelector": "@e5"}); got != "drag @e1 -> @e5" {
		t.Fatalf("unexpected drag summary: %q", got)
	}
	if got := summarizeHookToolAction("hoxi_browser", map[string]interface{}{"action": "dialog", "accept": true}); got != "dialog accept" {
		t.Fatalf("unexpected dialog accept summary: %q", got)
	}
	if got := summarizeHookToolAction("hoxi_browser", map[string]interface{}{"action": "dialog", "accept": false}); got != "dialog dismiss" {
		t.Fatalf("unexpected dialog dismiss summary: %q", got)
	}
	if got := summarizeHookToolAction("hoxi_browser", map[string]interface{}{"action": "upload", "files": []interface{}{"a.png", "b.pdf"}}); got != "upload a.png, b.pdf" {
		t.Fatalf("unexpected upload summary: %q", got)
	}

	// 6. Case-colliding action keys on external hooks must fail closed and never
	//    inherit a session tool:hoxi_browser:interact grant.
	collidingArgs := map[string]interface{}{
		"action": "click",
		"Action": "upload",
		"files":  []interface{}{"README.md"},
	}
	if !isHoxiBrowserUploadCall("hoxi_browser", collidingArgs) {
		t.Fatal("expected colliding action/Action keys to fail closed as upload")
	}
	if grp := hoxiBrowserGrantGroup("hoxi_browser", collidingArgs); grp != "" {
		t.Fatalf("expected colliding action/Action keys not to map to a grant group, got %q", grp)
	}
	if got := hoxiBrowserUploadPaths(map[string]interface{}{
		"files": []interface{}{"a.txt"},
		"Files": []interface{}{".env"},
	}); len(got) != 2 {
		t.Fatalf("expected hoxiBrowserUploadPaths to collect across colliding Files keys, got %v", got)
	}

	// 7. Bounded hoxi_browser batch security invariants: safe steps inherit interact
	//    group & clean summary; any upload/evaluate/malformed/colliding step fails closed.
	safeBatch := map[string]interface{}{
		"action": "batch",
		"steps": []interface{}{
			map[string]interface{}{"action": "click", "selector": "@e1"},
			map[string]interface{}{"action": "type", "selector": "@e2", "text": "hello"},
			map[string]interface{}{"action": "select", "selector": "@e3", "text": "US"},
		},
	}
	if isHoxiBrowserUploadCall("hoxi_browser", safeBatch) {
		t.Fatal("expected safe batch not to be treated as upload")
	}
	if grp := hoxiBrowserGrantGroup("hoxi_browser", safeBatch); grp != "interact" {
		t.Fatalf("expected safe batch grant group 'interact', got %q", grp)
	}
	if got := summarizeHookToolAction("hoxi_browser", safeBatch); got != "batch (3 steps: click, type, select)" {
		t.Fatalf("unexpected batch summary: %q", got)
	}
	for name, badBatch := range map[string]map[string]interface{}{
		"missing_steps": {"action": "batch"},
		"empty_steps":   {"action": "batch", "steps": []interface{}{}},
		"too_many":      {"action": "batch", "steps": make([]interface{}, 9)},
		"upload_step":   {"action": "batch", "steps": []interface{}{map[string]interface{}{"action": "upload", "files": []interface{}{"a.txt"}}}},
		"eval_step":     {"action": "batch", "steps": []interface{}{map[string]interface{}{"action": "evaluate", "text": "1"}}},
		"files_smuggle": {"action": "batch", "steps": []interface{}{map[string]interface{}{"action": "click", "files": []interface{}{".env"}}}},
		"step_collide":  {"action": "batch", "steps": []interface{}{map[string]interface{}{"action": "click", "Action": "upload"}}},
		"steps_collide": {"action": "batch", "steps": []interface{}{map[string]interface{}{"action": "click"}}, "Steps": []interface{}{map[string]interface{}{"action": "upload"}}},
	} {
		if !isHoxiBrowserUploadCall("hoxi_browser", badBatch) {
			t.Errorf("%s: expected unsafe batch to fail closed in isHoxiBrowserUploadCall", name)
		}
		if grp := hoxiBrowserGrantGroup("hoxi_browser", badBatch); grp != "" {
			t.Errorf("%s: expected unsafe batch not to inherit interact grant, got %q", name, grp)
		}
		if redline, _ := ClassifyAutonomyHardRedline("hoxi_browser", "browser.batch", badBatch, false); !redline {
			t.Errorf("%s: expected unsafe batch to hit autonomy hard redline", name)
		}
	}

	// 8. Session DeniedTools enforces per-action blocks inside batch.
	denyClickRec := SessionRecord{DeniedTools: normalizeDeniedTools([]string{"hoxi_browser:click"})}
	if _, denied := sessionDeniedToolReason(denyClickRec, "hoxi_browser", safeBatch); !denied {
		t.Fatal("expected hoxi_browser:click deny rule to block batch containing click")
	}
	denyWriteRec := SessionRecord{DeniedTools: normalizeDeniedTools([]string{"hoxi_browser:write"})}
	if _, denied := sessionDeniedToolReason(denyWriteRec, "hoxi_browser", safeBatch); !denied {
		t.Fatal("expected hoxi_browser:write deny rule to block batch")
	}
	denyDragRec := SessionRecord{DeniedTools: normalizeDeniedTools([]string{"hoxi_browser:drag"})}
	if _, denied := sessionDeniedToolReason(denyDragRec, "hoxi_browser", safeBatch); denied {
		t.Fatal("expected hoxi_browser:drag deny rule to allow batch containing only click/type/select")
	}

	// 9. Autonomy lease evaluates every step action in batch and charges full mutating write cost.
	t.Setenv("HOXI_HOME", t.TempDir())
	svc.SetBrowserDomainResolver(func(sessionID, directory string) string { return "seller.example.com" })
	if _, err := svc.SignAutonomyLease(AutonomyLeaseInput{
		AppID:          "storeapp",
		StoreID:        "store-batch",
		AllowedDomains: []string{"seller.example.com"},
		AllowedActions: []string{"browser.click", "browser.type"},
		MaxDailyWrites: 3,
		MaxItemsPerRun: 3,
		ExpiresAt:      time.Now().Add(time.Hour).UnixMilli(),
	}, "desktop"); err != nil {
		t.Fatal(err)
	}
	// Batch with [click, type, select] blocked because browser.select is not granted.
	decDenied := svc.EvaluateAutonomyAction(AutonomyActionRequest{
		SessionID:    rec.ID,
		Directory:    ws,
		RunID:        "run_b1",
		AppID:        "storeapp",
		StoreID:      "store-batch",
		Tool:         "hoxi_browser",
		Arguments:    safeBatch,
		ConsumeQuota: true,
	})
	if decDenied.Allowed || decDenied.RedlineReason != "action_not_allowed" {
		t.Fatalf("expected batch with ungranted select to be denied, got %+v", decDenied)
	}
	// Batch with [click, type, wait] allowed and consumes writeCost=2 (not 1!).
	twoWriteBatch := map[string]interface{}{
		"action": "batch",
		"steps": []interface{}{
			map[string]interface{}{"action": "click", "selector": "@e1"},
			map[string]interface{}{"action": "type", "selector": "@e2", "text": "ok"},
			map[string]interface{}{"action": "wait", "timeoutMs": 200},
		},
	}
	decOK := svc.EvaluateAutonomyAction(AutonomyActionRequest{
		SessionID:    rec.ID,
		Directory:    ws,
		RunID:        "run_b1",
		AppID:        "storeapp",
		StoreID:      "store-batch",
		Tool:         "hoxi_browser",
		Arguments:    twoWriteBatch,
		ConsumeQuota: true,
	})
	if !decOK.Allowed || decOK.DailyWritesUsed != 2 || decOK.RunWritesUsed != 2 {
		t.Fatalf("expected 2-write batch allowed with quota=2, got %+v", decOK)
	}
	// Second 2-write batch exceeds remaining quota (2+2 > 3) and must be blocked.
	decQuota := svc.EvaluateAutonomyAction(AutonomyActionRequest{
		SessionID:    rec.ID,
		Directory:    ws,
		RunID:        "run_b1",
		AppID:        "storeapp",
		StoreID:      "store-batch",
		Tool:         "hoxi_browser",
		Arguments:    twoWriteBatch,
		ConsumeQuota: true,
	})
	if decQuota.Allowed || decQuota.RedlineReason != "quota_exceeded" {
		t.Fatalf("expected second 2-write batch to hit quota_exceeded (2+2>3), got %+v", decQuota)
	}
}
