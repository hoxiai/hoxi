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

func TestDurableWorkflowSuspendApproveAndCrossRestartCheckpointResume(t *testing.T) {
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	wsDir := t.TempDir()

	var readCalls atomic.Int32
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
						{"name": "1688_catalog_read", "description": "Read catalog", "annotations": map[string]any{"readOnlyHint": true}},
						{"name": "1688_catalog_publish", "description": "Publish offer"},
					},
				},
			})
		case "tools/call":
			switch rpc.Params.Name {
			case "1688_catalog_read":
				n := readCalls.Add(1)
				raw, _ := json.Marshal(map[string]any{"items": []string{"offer-101", "offer-102"}, "callNo": n})
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result": map[string]any{
						"isError": false,
						"content": []map[string]any{{"type": "text", "text": string(raw)}},
					},
				})
			case "1688_catalog_publish":
				n := publishCalls.Add(1)
				offerID, _ := rpc.Params.Arguments["offerId"].(string)
				raw, _ := json.Marshal(map[string]any{"publishedOfferId": offerID, "writeNo": n})
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result": map[string]any{
						"isError": false,
						"content": []map[string]any{{"type": "text", "text": string(raw)}},
					},
				})
			}
		}
	}))
	defer remoteMCP.Close()

	makeStack := func(port string) (*runner.Service, *Gateway) {
		rSvc := runner.NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
		gw := NewExtensionTestGateway(wsDir, rSvc, nil)
		gw.SetWSBaseURL("ws://127.0.0.1:" + port)
		gw.SetGatewayToken("tok_" + port)
		gw.initDurableWorkflows()
		rSvc.RegisterRoutes(gw.mux)
		gw.mux.HandleFunc(workflowMCPPath, gw.handleWorkflowMCP)
		gw.registerDurableWorkflowRoutes()
		gw.SetConfiguredMCPResolver(func(string) map[string]any {
			return map[string]any{
				"1688-mcp": map[string]any{"type": "remote", "url": remoteMCP.URL, "enabled": true},
			}
		})
		return rSvc, gw
	}

	// Process #1: run workflow via hoxi_run_workflow -> read data -> checkpoint -> suspend for approval on publish!
	runner1, gw1 := makeStack("5481")
	info, _, err := runner1.CreateSession(runner.CreateSessionRequest{
		Title:     "Durable Restart Workflow",
		Directory: wsDir,
		Runtime:   string(runner.RuntimeAntigravity),
	}, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	rec, _ := runner1.Store().Meta(info.ID)
	entry, cleanup := gw1.issueWorkflowMCPEntry(rec, "build", "msg_durable_1")
	authHdr := entry["headers"].(map[string]string)["Authorization"]

	script := `
data = call_tool("1688_catalog_read", page=1)
checkpoint_set("fetchedCount", len(data["items"]))
pub = call_tool("1688_catalog_publish", offerId=data["items"][0], risk="low")
result = {
    "fetchedCount": checkpoint_get("fetchedCount"),
    "readCallNo": data["callNo"],
    "published": pub,
}
`
	callBody, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name": runner.BuiltInWorkflowMCPToolName,
			"arguments": map[string]any{
				"script":            script,
				"durable":           true,
				"suspendOnApproval": true,
				"appId":             "1688",
				"storeId":           "store-1688-default",
			},
		},
	})
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5481"+workflowMCPPath, strings.NewReader(string(callBody)))
	req.Host = "127.0.0.1:5481"
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", authHdr)
	w := httptest.NewRecorder()
	gw1.mux.ServeHTTP(w, req)

	var rpcResp struct {
		Result struct {
			IsError           bool           `json:"isError"`
			StructuredContent map[string]any `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &rpcResp); err != nil {
		t.Fatalf("decode suspend response: %v (raw=%s)", err, w.Body.String())
	}
	sc := rpcResp.Result.StructuredContent
	if rpcResp.Result.IsError || sc["status"] != string(workflow.StatusSuspendedApproval) {
		t.Fatalf("expected suspended_approval, got isError=%v sc=%+v", rpcResp.Result.IsError, sc)
	}
	runID, _ := sc["runId"].(string)
	approvalID, _ := sc["approvalId"].(string)
	if runID == "" || approvalID == "" {
		t.Fatalf("expected runId and approvalId in suspended payload, got %+v", sc)
	}
	if readCalls.Load() != 1 || publishCalls.Load() != 0 {
		t.Fatalf("expected 1 read and 0 publishes before approval, got read=%d publish=%d", readCalls.Load(), publishCalls.Load())
	}

	// Simulate FULL PROCESS RESTART: shut down Process #1 completely!
	cleanup()
	gw1.closeDurableWorkflows()
	runner1.CloseAll()

	// Process #2 boots fresh from the same HOXI_HOME disk state!
	runner2, gw2 := makeStack("5482")
	defer func() {
		gw2.closeDurableWorkflows()
		runner2.CloseAll()
	}()
	gw2.RecoverDurableWorkflows(context.Background())

	// Wait briefly until re-hydrated approval card appears in Process #2's gate.
	deadline := time.Now().Add(3 * time.Second)
	for !runner2.HasPendingApproval(rec.ID) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !runner2.HasPendingApproval(rec.ID) {
		t.Fatal("expected re-hydrated pending approval after simulated process restart")
	}

	// User approves the suspended step via /api/hoxi/permission/{approvalId}/reply on Process #2!
	replyReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5482/api/hoxi/permission/"+approvalID+"/reply", strings.NewReader(`{"reply":"once"}`))
	replyReq.Header.Set("Content-Type", "application/json")
	replyW := httptest.NewRecorder()
	gw2.mux.ServeHTTP(replyW, replyReq)
	if replyW.Code != http.StatusOK {
		t.Fatalf("permission reply HTTP %d: %s", replyW.Code, replyW.Body.String())
	}

	// Poll Process #2's durable workflow store until run completes!
	var finalRun workflow.RunRecord
	waitDeadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(waitDeadline) {
		if r, ok := gw2.DurableWorkflowStore().Get(runID); ok && r.Status.IsTerminal() {
			finalRun = r
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if finalRun.Status != workflow.StatusCompleted {
		t.Fatalf("expected resumed workflow to complete after restart+approval, got %+v", finalRun)
	}
	// Step 1 MUST have been served from checkpoint StepCache (NEVER re-executed!).
	if readCalls.Load() != 1 {
		t.Fatalf("expected read step to be replayed from StepCache (readCalls=1), got %d", readCalls.Load())
	}
	if publishCalls.Load() != 1 {
		t.Fatalf("expected publish step to execute once after approval, got %d", publishCalls.Load())
	}
	resMap, _ := finalRun.Result.(map[string]any)
	if resMap == nil || resMap["fetchedCount"] != float64(2) {
		t.Fatalf("expected checkpointed fetchedCount=2 in final result, got %+v", finalRun.Result)
	}
}

func TestDurableWorkflowScopedLeaseAndBrowserNeedsLoginHandoffResume(t *testing.T) {
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	wsDir := t.TempDir()

	runnerSvc := runner.NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
	t.Cleanup(runnerSvc.CloseAll)
	browserSvc := browser.New()
	t.Cleanup(browserSvc.Close)

	info, _, err := runnerSvc.CreateSession(runner.CreateSessionRequest{
		Title:     "Browser Handoff E2E",
		Directory: wsDir,
		Runtime:   string(runner.RuntimeNative),
	}, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	gw := NewExtensionTestGateway(wsDir, runnerSvc, browserSvc)
	gw.SetWSBaseURL("ws://127.0.0.1:5483")
	gw.SetGatewayToken("tok_handoff")
	gw.SetBrowserAgentToken("tok_browser_handoff")
	gw.initDurableWorkflows()
	gw.initBrowserHandoff()
	t.Cleanup(gw.closeDurableWorkflows)
	runnerSvc.RegisterRoutes(gw.mux)
	gw.registerDurableWorkflowRoutes()
	gw.registerBrowserHandoffRoutes()

	var notifyCount atomic.Int32
	gw.SetDesktopNotifier(func(n DesktopNotification) error {
		notifyCount.Add(1)
		return nil
	})

	// Sign a desktop policy lease authorizing browser.navigate and browser.click on *.1688.com.
	lease, err := runnerSvc.SignAutonomyLease(runner.AutonomyLeaseInput{
		AppID:          "1688",
		StoreID:        "store-1688-default",
		AllowedDomains: []string{"*.1688.com"},
		AllowedActions: []string{"browser.navigate", "browser.click"},
		MaxItemsPerRun: 5,
		MaxDailyWrites: 10,
		ExpiresAt:      time.Now().Add(time.Hour).UnixMilli(),
	}, "desktop")
	if err != nil {
		t.Fatalf("SignAutonomyLease: %v", err)
	}
	runnerSvc.SetBrowserDomainResolver(func(string, string) string { return "https://work.1688.com/offer/list" })

	// Fake /api/hoxi/browser/action returning needs_login on first navigate, then logged-in page after human takeover!
	var loggedIn atomic.Bool
	var navCalls atomic.Int32
	var clickCalls atomic.Int32
	gw.mux.HandleFunc("/api/hoxi/browser/action", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		act, _ := body["action"].(string)
		w.Header().Set("Content-Type", "application/json")
		switch act {
		case "navigate":
			navCalls.Add(1)
			if !loggedIn.Load() {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"url":    "https://login.1688.com/member/signin.htm",
					"title":  "1688登录",
					"manual": true,
					"handoffRequired": map[string]any{
						"reason": browser.HandoffReasonNeedsLogin,
						"url":    "https://login.1688.com/member/signin.htm",
						"title":  "1688登录",
						"detail": "session expired",
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"url":    "https://work.1688.com/offer/list",
				"title":  "1688卖家工作台",
				"manual": false,
			})
		case "click":
			clickCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"url":     "https://work.1688.com/offer/list",
				"title":   "1688卖家工作台",
				"clicked": true,
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		}
	})

	script := `
nav = call_tool("hoxi_browser", action="navigate", url="https://work.1688.com/offer/list")
clk = call_tool("hoxi_browser", action="click", selector="@e1")
result = {"url": nav["url"], "clicked": clk["clicked"]}
`
	run, err := gw.StartDurableWorkflow(context.Background(), workflow.CreateRunInput{
		SessionID: info.ID,
		Directory: wsDir,
		AppID:     "1688",
		StoreID:   "store-1688-default",
		LeaseID:   lease.ID,
		Script:    script,
	}, true)
	if err != nil {
		t.Fatalf("StartDurableWorkflow: %v", err)
	}
	if run.Status != workflow.StatusSuspendedHandoff || run.Suspension == nil || run.Suspension.Reason != browser.HandoffReasonNeedsLogin {
		t.Fatalf("expected suspended_handoff(needs_login), got %+v", run)
	}
	handoffID := run.Suspension.HandoffID
	if handoffID == "" {
		t.Fatal("expected handoffId on suspended run")
	}
	if notifyCount.Load() == 0 {
		t.Fatal("expected desktop notification when needs_login handoff triggered")
	}
	// Store lock MUST be released while suspended so the user can sign in freely!
	if holder, held := gw.StoreLockManager().Holder("1688", "store-1688-default"); held {
		t.Fatalf("expected store lock released during human handoff, still held by %+v", holder)
	}

	// User completes login in visible browser, then clicks "交回控制权" (POST /api/hoxi/browser/handoff/{id}/resume)!
	loggedIn.Store(true)
	resumeReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5483/api/hoxi/browser/handoff/"+handoffID+"/resume", nil)
	resumeReq.Header.Set(gatewayTokenHeader, "tok_handoff")
	resumeW := httptest.NewRecorder()
	gw.mux.ServeHTTP(resumeW, resumeReq)
	if resumeW.Code != http.StatusOK {
		t.Fatalf("handoff resume HTTP %d: %s", resumeW.Code, resumeW.Body.String())
	}

	// Poll until resumed workflow finishes!
	var completed workflow.RunRecord
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if latest, ok := gw.DurableWorkflowStore().Get(run.ID); ok && latest.Status.IsTerminal() {
			completed = latest
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if completed.Status != workflow.StatusCompleted {
		t.Fatalf("expected workflow to complete after handoff return, got %+v", completed)
	}
	if navCalls.Load() != 2 || clickCalls.Load() != 1 {
		t.Fatalf("expected 2 navigate attempts (before/after login) and 1 click, got nav=%d click=%d", navCalls.Load(), clickCalls.Load())
	}
	resMap, _ := completed.Result.(map[string]any)
	if resMap == nil || resMap["url"] != "https://work.1688.com/offer/list" || resMap["clicked"] != true {
		t.Fatalf("unexpected resumed workflow result: %+v", completed.Result)
	}
	// Structured autonomy audit log MUST record the lease-authorized writes!
	audits := runnerSvc.ListAutonomyAudit(runner.AutonomyAuditFilter{AppID: "1688", StoreID: "store-1688-default", LeaseID: lease.ID})
	if len(audits) < 2 {
		t.Fatalf("expected structured autonomy audit entries for leased browser steps, got %+v", audits)
	}
}

func TestDurableWorkflowStoreLockMutualExclusionAndKillSwitch(t *testing.T) {
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	wsDir := t.TempDir()

	runnerSvc := runner.NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
	t.Cleanup(runnerSvc.CloseAll)
	gw := NewExtensionTestGateway(wsDir, runnerSvc, nil)
	gw.SetWSBaseURL("ws://127.0.0.1:5484")
	gw.SetGatewayToken("tok_lock_kill")
	gw.initDurableWorkflows()
	t.Cleanup(gw.closeDurableWorkflows)
	runnerSvc.RegisterRoutes(gw.mux)
	gw.registerDurableWorkflowRoutes()

	info, _, err := runnerSvc.CreateSession(runner.CreateSessionRequest{
		Title:     "Lock and KillSwitch E2E",
		Directory: wsDir,
		Runtime:   string(runner.RuntimeNative),
	}, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	lease, err := runnerSvc.SignAutonomyLease(runner.AutonomyLeaseInput{
		AppID:          "1688",
		StoreID:        "store-1688-lock",
		AllowedDomains: []string{"*.1688.com"},
		AllowedActions: []string{"browser.click"},
		MaxItemsPerRun: 5,
		MaxDailyWrites: 10,
		ExpiresAt:      time.Now().Add(time.Hour).UnixMilli(),
	}, "desktop")
	if err != nil {
		t.Fatalf("SignAutonomyLease: %v", err)
	}

	// Simulate an active foreground chat holding the (appId, storeId) browser/write lock.
	fgLock, lockErr := gw.StoreLockManager().Acquire(context.Background(), "1688", "store-1688-lock", "foreground_chat", "ses_fg", info.ID)
	if lockErr != nil {
		t.Fatalf("foreground Acquire: %v", lockErr)
	}

	// A durable workflow targeting the same (appId, storeId) MUST block and fail with ErrStoreLocked when the foreground chat holds the store lock!
	lockCtx, lockCancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	conflictRun, err := gw.StartDurableWorkflow(lockCtx, workflow.CreateRunInput{
		SessionID: info.ID,
		Directory: wsDir,
		AppID:     "1688",
		StoreID:   "store-1688-lock",
		LeaseID:   lease.ID,
		Script:    `result = {"ok": True}`,
	}, true)
	lockCancel()
	if err == nil {
		t.Fatalf("expected store lock contention error, got run=%+v", conflictRun)
	}
	if !strings.Contains(strings.ToLower(err.Error()), "locked") && !strings.Contains(strings.ToLower(err.Error()), "lock") {
		t.Fatalf("expected locked error, got %v", err)
	}
	fgLock.Release()

	// Now start a durable workflow that suspends on approval, then fire the emergency Kill Switch!
	remoteMCP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		w.Header().Set("Content-Type", "application/json")
		if rpc.Method == "tools/list" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc.ID,
				"result": map[string]any{
					"tools": []map[string]any{{"name": "1688_catalog_publish", "description": "Publish"}},
				},
			})
		}
	}))
	defer remoteMCP.Close()
	gw.SetConfiguredMCPResolver(func(string) map[string]any {
		return map[string]any{"1688-mcp": map[string]any{"type": "remote", "url": remoteMCP.URL, "enabled": true}}
	})

	suspRun, err := gw.StartDurableWorkflow(context.Background(), workflow.CreateRunInput{
		SessionID: info.ID,
		Directory: wsDir,
		AppID:     "1688",
		StoreID:   "store-1688-lock",
		LeaseID:   lease.ID,
		Script:    `result = call_tool("1688_catalog_publish", offerId="999", delete=True)`,
	}, true)
	if err != nil {
		t.Fatalf("StartDurableWorkflow for kill switch: %v", err)
	}
	if suspRun.Status != workflow.StatusSuspendedApproval {
		t.Fatalf("expected suspended_approval before kill switch, got %+v", suspRun)
	}

	// Trigger Emergency Kill Switch via HTTP endpoint!
	killReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5484/api/hoxi/permission/autonomy/kill-switch",
		strings.NewReader(`{"appId":"1688","storeId":"store-1688-lock","reason":"emergency stop"}`))
	killReq.Header.Set("Content-Type", "application/json")
	killReq.Header.Set(gatewayTokenHeader, "tok_lock_kill")
	killW := httptest.NewRecorder()
	gw.mux.ServeHTTP(killW, killReq)
	if killW.Code != http.StatusOK {
		t.Fatalf("kill-switch HTTP %d: %s", killW.Code, killW.Body.String())
	}

	// Lease MUST be revoked AND suspended durable workflow MUST be cancelled immediately!
	var foundRevoked bool
	for _, item := range runnerSvc.ListAutonomyLeases("1688", "store-1688-lock", false) {
		if item.ID == lease.ID && item.Revoked {
			foundRevoked = true
			break
		}
	}
	if !foundRevoked {
		t.Fatalf("expected lease %s revoked by kill switch", lease.ID)
	}
	afterRun, ok := gw.DurableWorkflowStore().Get(suspRun.ID)
	if !ok || afterRun.Status != workflow.StatusCancelled {
		t.Fatalf("expected suspended durable workflow cancelled by kill switch, got %+v", afterRun)
	}
}

func TestWorkflow1688PublishHealthConcurrentAndBrowserLeaseAutoScope(t *testing.T) {
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	wsDir := t.TempDir()

	var healthCalls atomic.Int32
	var rulesCalls atomic.Int32
	var pushPlanCalls atomic.Int32
	var syncHealthCalls atomic.Int32
	var dossierCalls atomic.Int32

	local1688 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
				"jsonrpc": "2.0", "id": rpc.ID,
				"result": map[string]any{
					"tools": []map[string]any{
						{"name": "1688_store_rules", "description": "Store rules"},
						{"name": "1688_catalog_push_plan", "description": "Push plan"},
						{"name": "1688_catalog_sync_online", "description": "Sync online"},
						{"name": "1688_analysis_dossier", "description": "Analysis dossier"},
						{"name": "1688_catalog_publish", "description": "Catalog publish"},
					},
				},
			})
		case "tools/call":
			var payload map[string]any
			switch rpc.Params.Name {
			case "1688_store_rules":
				rulesCalls.Add(1)
				payload = map[string]any{"ok": true, "rules": map[string]any{"autonomy": map[string]any{"mode": "draft_copilot"}}}
			case "1688_catalog_push_plan":
				pushPlanCalls.Add(1)
				payload = map[string]any{"ok": true, "apiConfigured": false, "channel": "browser"}
			case "1688_catalog_sync_online":
				syncHealthCalls.Add(1)
				payload = map[string]any{"ok": true, "configured": false, "reason": "unconfigured"}
			case "1688_analysis_dossier":
				dossierCalls.Add(1)
				payload = map[string]any{"ok": true, "evidenceQuality": map[string]any{"autonomyGate": map[string]any{"requestedMode": "draft_copilot"}}}
			case "1688_catalog_publish":
				healthCalls.Add(1)
				payload = map[string]any{"ok": true, "configured": false, "action": rpc.Params.Arguments["action"]}
			}
			raw, _ := json.Marshal(payload)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": rpc.ID,
				"result": map[string]any{
					"isError":           false,
					"content":           []map[string]any{{"type": "text", "text": string(raw)}},
					"structuredContent": payload,
				},
			})
		}
	}))
	defer local1688.Close()

	runnerSvc := runner.NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
	t.Cleanup(runnerSvc.CloseAll)
	browserSvc := browser.New()
	t.Cleanup(browserSvc.Close)

	gw := NewExtensionTestGateway(wsDir, runnerSvc, browserSvc)
	gw.SetWSBaseURL("ws://127.0.0.1:5489")
	gw.SetGatewayToken("tok_5489")
	gw.SetBrowserAgentToken("tok_browser_5489")
	gw.initDurableWorkflows()
	t.Cleanup(gw.closeDurableWorkflows)
	runnerSvc.RegisterRoutes(gw.mux)
	gw.mux.HandleFunc(workflowMCPPath, gw.handleWorkflowMCP)
	gw.registerDurableWorkflowRoutes()

	// Mount work-local-1688 via extension so resolveSessionWorkScope infers ("1688", "store-auto") automatically!
	gw.extensions = append(gw.extensions, stubSessionMCPExt{
		servers: map[string]any{
			"work-local-1688": map[string]any{
				"type":    "remote",
				"url":     local1688.URL + "?sessionID=ses_1&storeId=store-auto",
				"enabled": true,
			},
		},
	})

	info, _, err := runnerSvc.CreateSession(runner.CreateSessionRequest{
		Title:     "1688 Workflow Acceptance",
		Directory: wsDir,
		Runtime:   string(runner.RuntimeAntigravity),
	}, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Sign desktop Policy Lease for ("1688", "store-auto") with browser.type & browser.upload (WITHOUT calling BindSessionAutonomyScope!).
	if _, err := runnerSvc.SignAutonomyLease(runner.AutonomyLeaseInput{
		AppID:          "1688",
		StoreID:        "store-auto",
		AllowedDomains: []string{"*.1688.com"},
		AllowedActions: []string{"browser.type", "browser.upload"},
		MaxItemsPerRun: 5,
		MaxDailyWrites: 10,
		ExpiresAt:      time.Now().Add(time.Hour).UnixMilli(),
	}, "desktop"); err != nil {
		t.Fatalf("SignAutonomyLease: %v", err)
	}
	runnerSvc.SetBrowserDomainResolver(func(string, string) string { return "https://offer.1688.com/offer/post/fill_product_info.htm" })

	var browserTypeCalls atomic.Int32
	gw.mux.HandleFunc("/api/hoxi/browser/action", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["action"] == "type" {
			browserTypeCalls.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "action": body["action"]})
	})

	rec, _ := runnerSvc.Store().Meta(info.ID)
	entry, cleanup := gw.issueWorkflowMCPEntry(rec, "build", "msg_accept_1")
	defer cleanup()
	authHdr := entry["headers"].(map[string]string)["Authorization"]

	postWF := func(id int, method string, params any) map[string]any {
		raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5489"+workflowMCPPath, strings.NewReader(string(raw)))
		req.Host = "127.0.0.1:5489"
		req.RemoteAddr = "127.0.0.1:22345"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", authHdr)
		w := httptest.NewRecorder()
		gw.mux.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("workflow %s HTTP %d: %s", method, w.Code, w.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode %s: %v", method, err)
		}
		return out
	}

	// 1. tools/list reflects active leased browser actions and leaseId schema property.
	listResp := postWF(1, "tools/list", map[string]any{})
	listRaw, _ := json.Marshal(listResp)
	if !strings.Contains(string(listRaw), "leased: browser.type, browser.upload") || !strings.Contains(string(listRaw), `"leaseId"`) {
		t.Fatalf("expected leased browser actions and leaseId in tools/list, got %s", string(listRaw))
	}

	// 2. Inside durable+suspendOnApproval workflow:
	//    - 1688_catalog_publish(action="health") executes directly (NOT suspended_approval!)
	//    - concurrent batch of rules + push_plan + sync_online(health) + dossier all succeed
	//    - leased hoxi_browser(action="type") executes directly via auto-resolved work-local-1688 scope!
	script := `
from concurrent.futures import ThreadPoolExecutor
health = call_tool("1688_catalog_publish", action="health")
with ThreadPoolExecutor(max_workers=4) as pool:
    f1 = pool.submit(call_tool, "1688_store_rules", action="get")
    f2 = pool.submit(call_tool, "1688_catalog_push_plan", action="plan", id="p1")
    f3 = pool.submit(call_tool, "1688_catalog_sync_online", target="health")
    f4 = pool.submit(call_tool, "1688_analysis_dossier", scope="store")
    r1, r2, r3, r4 = f1.result(), f2.result(), f3.result(), f4.result()
typed = call_tool("hoxi_browser", action="type", selector="@e1", text="240W快充线")
result = {"health": health, "rules": r1, "plan": r2, "syncHealth": r3, "dossier": r4, "typed": typed}
`
	execResp := postWF(2, "tools/call", map[string]any{
		"name": runner.BuiltInWorkflowMCPToolName,
		"arguments": map[string]any{
			"script":            script,
			"durable":           true,
			"suspendOnApproval": true,
		},
	})
	resMap, _ := execResp["result"].(map[string]any)
	sc, _ := resMap["structuredContent"].(map[string]any)
	if resMap["isError"] == true || sc["status"] != string(workflow.StatusCompleted) {
		t.Fatalf("expected completed workflow without suspension, got %+v", execResp)
	}
	if healthCalls.Load() != 1 || rulesCalls.Load() != 1 || pushPlanCalls.Load() != 1 || syncHealthCalls.Load() != 1 || dossierCalls.Load() != 1 || browserTypeCalls.Load() != 1 {
		t.Fatalf("unexpected call counts: health=%d rules=%d plan=%d sync=%d dossier=%d type=%d",
			healthCalls.Load(), rulesCalls.Load(), pushPlanCalls.Load(), syncHealthCalls.Load(), dossierCalls.Load(), browserTypeCalls.Load())
	}

	// 3. Unleased browser.click under suspendOnApproval=true suspends cleanly as suspended_approval!
	suspResp := postWF(3, "tools/call", map[string]any{
		"name": runner.BuiltInWorkflowMCPToolName,
		"arguments": map[string]any{
			"script":            `result = call_tool("hoxi_browser", action="click", selector="@e9")`,
			"suspendOnApproval": true,
		},
	})
	suspRes, _ := suspResp["result"].(map[string]any)
	suspSC, _ := suspRes["structuredContent"].(map[string]any)
	if suspRes["isError"] == true || suspSC["status"] != string(workflow.StatusSuspendedApproval) {
		t.Fatalf("expected unleased browser.click to suspend cleanly, got %+v", suspResp)
	}
}
