package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/browser"
	"github.com/hoxiai/hoxi/internal/runner"
	"github.com/hoxiai/hoxi/internal/statusbar"
	"github.com/hoxiai/hoxi/internal/workflow"
	"github.com/hoxiai/hoxi/internal/worktree"
)

func TestWorkflowMCPCrossStoreScopeSpoofingAndCrossSessionRunIDRejected(t *testing.T) {
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	wsA := t.TempDir()
	wsB := t.TempDir()

	runnerSvc := runner.NewService(wsA, worktree.NewManager(wsA), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
	t.Cleanup(runnerSvc.CloseAll)
	browserSvc := browser.New()
	t.Cleanup(browserSvc.Close)

	gw := NewExtensionTestGateway(wsA, runnerSvc, browserSvc)
	gw.SetWSBaseURL("ws://127.0.0.1:5486")
	gw.SetGatewayToken("tok_wf_scope_sec")
	gw.SetBrowserAgentToken("tok_browser_scope_sec")
	gw.initDurableWorkflows()
	t.Cleanup(gw.closeDurableWorkflows)
	runnerSvc.RegisterRoutes(gw.mux)
	gw.mux.HandleFunc(workflowMCPPath, gw.handleWorkflowMCP)

	var clickCalls atomic.Int32
	gw.mux.HandleFunc("/api/hoxi/browser/action", func(w http.ResponseWriter, r *http.Request) {
		clickCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	})

	// Sign desktop lease ONLY for ("demo-app", "store-victim").
	victimLease, err := runnerSvc.SignAutonomyLease(runner.AutonomyLeaseInput{
		AppID:          "demo-app",
		StoreID:        "store-victim",
		AllowedDomains: []string{"*.example.com"},
		AllowedActions: []string{"browser.click"},
		MaxItemsPerRun: 5,
		MaxDailyWrites: 10,
		ExpiresAt:      time.Now().Add(time.Hour).UnixMilli(),
	}, "desktop")
	if err != nil {
		t.Fatalf("SignAutonomyLease: %v", err)
	}
	runnerSvc.SetBrowserDomainResolver(func(string, string) string { return "https://admin.example.com/item" })

	postWF := func(authHdr string, args map[string]any) (bool, map[string]any) {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      runner.BuiltInWorkflowMCPToolName,
				"arguments": args,
			},
		})
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5486"+workflowMCPPath, strings.NewReader(string(raw)))
		req.Host = "127.0.0.1:5486"
		req.RemoteAddr = "127.0.0.1:22345"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", authHdr)
		w := httptest.NewRecorder()
		gw.mux.ServeHTTP(w, req)
		var resp struct {
			Result struct {
				IsError           bool           `json:"isError"`
				StructuredContent map[string]any `json:"structuredContent"`
			} `json:"result"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode MCP response: %v (raw=%s)", err, w.Body.String())
		}
		return resp.Result.IsError, resp.Result.StructuredContent
	}

	// 1. Bound session ("demo-app", "store-attacker") tries to spoof storeId="store-victim" -> REJECTED!
	sessBound, _, err := runnerSvc.CreateSession(runner.CreateSessionRequest{
		Title: "Bound Attacker", Directory: wsA, Runtime: string(runner.RuntimeAntigravity),
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := runnerSvc.BindSessionAutonomyScope(sessBound.ID, runner.AutonomySessionScope{
		AppID: "demo-app", StoreID: "store-attacker",
	}); err != nil {
		t.Fatal(err)
	}
	recBound, _ := runnerSvc.Store().Meta(sessBound.ID)
	entryBound, cleanBound := gw.issueWorkflowMCPEntry(recBound, "build", "msg_spoof_1")
	defer cleanBound()
	authBound := entryBound["headers"].(map[string]string)["Authorization"]

	isErr, sc := postWF(authBound, map[string]any{
		"script":  `result = call_tool("hoxi_browser", action="click", selector="@e1")`,
		"appId":   "demo-app",
		"storeId": "store-victim",
		"leaseId": victimLease.ID,
	})
	if !isErr || sc["denied"] != true || !strings.Contains(strings.ToLower(sc["error"].(string)), "conflict") {
		t.Fatalf("expected conflicting storeId spoofing rejected, got isErr=%v sc=%+v", isErr, sc)
	}
	if clickCalls.Load() != 0 {
		t.Fatalf("spoofed cross-store click executed %d times", clickCalls.Load())
	}

	// 2. Unbound session tries to claim ("demo-app", "store-victim", victimLease.ID) -> LLM scope ignored, lease NOT used!
	sessUnbound, _, err := runnerSvc.CreateSession(runner.CreateSessionRequest{
		Title: "Unbound Spoofer", Directory: wsB, Runtime: string(runner.RuntimeAntigravity),
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	recUnbound, _ := runnerSvc.Store().Meta(sessUnbound.ID)
	entryUnbound, cleanUnbound := gw.issueWorkflowMCPEntry(recUnbound, "build", "msg_spoof_2")
	defer cleanUnbound()
	authUnbound := entryUnbound["headers"].(map[string]string)["Authorization"]

	isErr, sc = postWF(authUnbound, map[string]any{
		"script":  `result = call_tool("hoxi_browser", action="click", selector="@e1")`,
		"appId":   "demo-app",
		"storeId": "store-victim",
		"leaseId": victimLease.ID,
	})
	if !isErr || clickCalls.Load() != 0 {
		t.Fatalf("unbound session hijacked victim lease: isErr=%v clicks=%d sc=%+v", isErr, clickCalls.Load(), sc)
	}

	// 3. Cross-session runId resume, read-only mode resume, directory mismatch, and missing runId -> ALL REJECTED!
	runA, err := gw.DurableWorkflowStore().Create(workflow.CreateRunInput{
		SessionID: sessBound.ID,
		Directory: wsA,
		Script:    `result = {"ok": True}`,
	})
	if err != nil {
		t.Fatalf("Create runA: %v", err)
	}

	// Different session (sessUnbound) trying to resume sessBound's runId -> rejected.
	isErr, sc = postWF(authUnbound, map[string]any{"runId": runA.ID})
	if !isErr || sc["denied"] != true {
		t.Fatalf("cross-session runId resume should be denied, got isErr=%v sc=%+v", isErr, sc)
	}

	// Same session in read-only "plan" mode -> rejected.
	entryPlan, cleanPlan := gw.issueWorkflowMCPEntry(recBound, "plan", "msg_plan_resume")
	defer cleanPlan()
	isErr, sc = postWF(entryPlan["headers"].(map[string]string)["Authorization"], map[string]any{"runId": runA.ID})
	if !isErr || sc["denied"] != true {
		t.Fatalf("plan mode runId resume should be denied, got isErr=%v sc=%+v", isErr, sc)
	}

	// Same session with mismatched directory -> rejected.
	runWrongDir, err := gw.DurableWorkflowStore().Create(workflow.CreateRunInput{
		SessionID: sessBound.ID,
		Directory: wsB,
		Script:    `result = {"ok": True}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	isErr, sc = postWF(authBound, map[string]any{"runId": runWrongDir.ID})
	if !isErr || sc["denied"] != true {
		t.Fatalf("directory-mismatched runId resume should be denied, got isErr=%v sc=%+v", isErr, sc)
	}

	// Unknown runId -> rejected.
	isErr, sc = postWF(authBound, map[string]any{"runId": "wfr_does_not_exist"})
	if !isErr || sc["denied"] != true {
		t.Fatalf("unknown runId resume should be denied, got isErr=%v sc=%+v", isErr, sc)
	}
}

func TestDurableWorkflowFastApprovalWhileSuspendedProcessExitingRelaunches(t *testing.T) {
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	wsDir := t.TempDir()

	var publishCalls atomic.Int32
	remoteMCP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		w.Header().Set("Content-Type", "application/json")
		switch rpc.Method {
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc.ID,
				"result": map[string]any{
					"tools": []map[string]any{
						{"name": "demo_catalog_publish", "description": "Publish item"},
					},
				},
			})
		case "tools/call":
			n := publishCalls.Add(1)
			raw, _ := json.Marshal(map[string]any{"published": true, "callNo": n})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc.ID,
				"result": map[string]any{
					"isError": false,
					"content": []map[string]any{{"type": "text", "text": string(raw)}},
				},
			})
		}
	}))
	defer remoteMCP.Close()

	runnerSvc := runner.NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
	t.Cleanup(runnerSvc.CloseAll)
	gw := NewExtensionTestGateway(wsDir, runnerSvc, nil)
	gw.SetWSBaseURL("ws://127.0.0.1:5487")
	gw.SetGatewayToken("tok_wf_race")
	gw.initDurableWorkflows()
	t.Cleanup(gw.closeDurableWorkflows)
	runnerSvc.RegisterRoutes(gw.mux)
	gw.SetConfiguredMCPResolver(func(string) map[string]any {
		return map[string]any{"demo-mcp": map[string]any{"type": "remote", "url": remoteMCP.URL, "enabled": true}}
	})

	info, _, err := runnerSvc.CreateSession(runner.CreateSessionRequest{
		Title: "Fast Approval Race Test", Directory: wsDir, Runtime: string(runner.RuntimeNative),
	}, "")
	if err != nil {
		t.Fatal(err)
	}

	// Approve IMMEDIATELY upon permission.asked (while Python's finally block keeps the suspended process alive for 250ms!).
	events, unsub := runnerSvc.Subscribe(info.ID)
	defer unsub()
	go func() {
		deadline := time.After(5 * time.Second)
		for {
			select {
			case ev := <-events:
				if ev.Type != "permission.asked" {
					continue
				}
				pid, _ := ev.Properties["id"].(string)
				if pid == "" {
					continue
				}
				replyReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5487/api/hoxi/permission/"+pid+"/reply", strings.NewReader(`{"reply":"once"}`))
				replyReq.Header.Set("Content-Type", "application/json")
				gw.mux.ServeHTTP(httptest.NewRecorder(), replyReq)
				return
			case <-deadline:
				return
			}
		}
	}()

	// Python sleeps 250ms in finally after receiving the suspended response, guaranteeing
	// MarkApprovalResolved transitions Status -> StatusPending BEFORE executeWorkflowCore exits!
	script := `
import time
try:
    pub = call_tool("demo_catalog_publish", id="item-1")
    result = {"published": pub["published"], "callNo": pub["callNo"]}
finally:
    time.sleep(0.25)
`
	firstRun, err := gw.StartDurableWorkflow(context.Background(), workflow.CreateRunInput{
		SessionID: info.ID,
		Directory: wsDir,
		Script:    script,
	}, true)
	if err != nil {
		t.Fatalf("StartDurableWorkflow: %v", err)
	}
	if firstRun.Status == workflow.StatusFailed {
		t.Fatalf("first run unexpectedly failed: %+v", firstRun)
	}

	// Wait for the relaunched run to execute demo_catalog_publish and reach StatusCompleted!
	var finalRun workflow.RunRecord
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if cur, ok := gw.DurableWorkflowStore().Get(firstRun.ID); ok && cur.Status == workflow.StatusCompleted {
			finalRun = cur
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if finalRun.Status != workflow.StatusCompleted {
		cur, _ := gw.DurableWorkflowStore().Get(firstRun.ID)
		t.Fatalf("expected relaunched durable run to complete after fast approval race, got %+v", cur)
	}
	if publishCalls.Load() != 1 {
		t.Fatalf("expected demo_catalog_publish to execute exactly once after relaunch, got %d", publishCalls.Load())
	}
	resMap, _ := finalRun.Result.(map[string]any)
	if resMap == nil || resMap["published"] != true {
		t.Fatalf("expected published=true in final result, got %+v", finalRun.Result)
	}
}
