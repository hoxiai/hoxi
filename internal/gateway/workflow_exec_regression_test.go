package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/runner"
	"github.com/hoxiai/hoxi/internal/statusbar"
	"github.com/hoxiai/hoxi/internal/subproc"
	"github.com/hoxiai/hoxi/internal/workflow"
	"github.com/hoxiai/hoxi/internal/worktree"
)

func setupWorkflowRegressionGateway(t *testing.T, tools []map[string]any, onCall func(name string, args map[string]any) map[string]any) (*Gateway, *runner.Service, runner.SessionRecord, string, func()) {
	t.Helper()
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	wsDir := t.TempDir()

	remoteMCP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&rpc); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch rpc.Method {
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc.ID,
				"result":  map[string]any{"tools": tools},
			})
		case "tools/call":
			res := map[string]any{"ok": true}
			if onCall != nil {
				res = onCall(rpc.Params.Name, rpc.Params.Arguments)
			}
			rawRes, _ := json.Marshal(res)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc.ID,
				"result": map[string]any{
					"isError": false,
					"content": []map[string]any{{"type": "text", "text": string(rawRes)}},
				},
			})
		}
	}))
	t.Cleanup(remoteMCP.Close)

	runnerSvc := runner.NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
	t.Cleanup(runnerSvc.CloseAll)
	info, _, err := runnerSvc.CreateSession(runner.CreateSessionRequest{
		Title:     "Workflow Regression Test",
		Directory: wsDir,
		Runtime:   string(runner.RuntimeAntigravity),
	}, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	rec, _ := runnerSvc.Store().Meta(info.ID)

	g := NewExtensionTestGateway(wsDir, runnerSvc, nil)
	g.SetWSBaseURL("ws://127.0.0.1:5495")
	g.SetGatewayToken("tok_gw_reg")
	runnerSvc.RegisterRoutes(g.mux)
	g.mux.HandleFunc(workflowMCPPath, g.handleWorkflowMCP)
	g.SetConfiguredMCPResolver(func(string) map[string]any {
		return map[string]any{
			"store-mcp": map[string]any{"type": "remote", "url": remoteMCP.URL, "enabled": true},
		}
	})

	entry, cleanup := g.issueWorkflowMCPEntry(rec, "build", "msg_reg_1")
	authHdr := entry["headers"].(map[string]string)["Authorization"]
	return g, runnerSvc, rec, authHdr, cleanup
}

func TestWorkflowLargeResultExceeding64KBParsedWithoutFlippingOKOrTreatingLogAsError(t *testing.T) {
	g, _, _, authHdr, cleanup := setupWorkflowRegressionGateway(t, []map[string]any{
		{"name": "store_catalog_list", "description": "List catalog", "annotations": map[string]any{"readOnlyHint": true}},
	}, func(name string, _ map[string]any) map[string]any {
		return map[string]any{"count": 100}
	})
	defer cleanup()

	// Return >160KB JSON result AND emit normal log() lines AND >70KB print() stdout.
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      10,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "hoxi_run_workflow",
			"arguments": map[string]any{
				"script": strings.Join([]string{
					`log("step 1: starting large batch")`,
					`meta = call_tool("store_catalog_list")`,
					`print("noisy-stdout-" * 6000)`,
					`log("step 2: building 180KB structured result")`,
					`result = {"count": meta["count"], "items": [{"id": i, "payload": "x" * 900} for i in range(200)]}`,
					`log("step 3: complete")`,
				}, "\n"),
			},
		},
	})
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5495"+workflowMCPPath, strings.NewReader(string(body)))
	req.Host = "127.0.0.1:5495"
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", authHdr)
	w := httptest.NewRecorder()
	g.mux.ServeHTTP(w, req)

	var resp struct {
		Result struct {
			IsError           bool           `json:"isError"`
			StructuredContent map[string]any `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v (raw=%s)", err, w.Body.String())
	}
	sc := resp.Result.StructuredContent
	if resp.Result.IsError || sc["ok"] != true {
		t.Fatalf("large >64KB result must stay ok=true and not fail, got: %s", w.Body.String())
	}
	if errStr, _ := sc["error"].(string); errStr != "" {
		t.Fatalf("normal log() output must never be copied into error, got %q", errStr)
	}
	if sc["resultTruncated"] != true {
		t.Fatalf("expected oversized result to set resultTruncated=true, got %+v", sc)
	}
	resPath, _ := sc["resultPath"].(string)
	if resPath == "" {
		t.Fatalf("expected spilled resultPath for oversized result, got %+v", sc)
	}
	t.Cleanup(func() { _ = os.Remove(resPath) })
	spilledBytes, err := os.ReadFile(resPath)
	if err != nil {
		t.Fatalf("read spilled resultPath %s: %v", resPath, err)
	}
	var fullResult map[string]any
	if err := json.Unmarshal(spilledBytes, &fullResult); err != nil {
		t.Fatalf("spilled resultPath must contain valid full JSON: %v", err)
	}
	items, _ := fullResult["items"].([]any)
	if len(items) != 200 {
		t.Fatalf("expected 200 items in spilled result file, got %d", len(items))
	}
	toolCalls, _ := sc["toolCalls"].([]any)
	if len(toolCalls) != 1 {
		t.Fatalf("expected complete toolCalls preserved, got %+v", sc["toolCalls"])
	}
	if len(w.Body.Bytes()) > workflowMaxMCPResponseBytes+16<<10 {
		t.Fatalf("expected MCP response to stay bounded, got %d bytes", len(w.Body.Bytes()))
	}
}

func TestWorkflowRunErrNilNeverTreatsNormalStderrLogsAsError(t *testing.T) {
	g, _, _, authHdr, cleanup := setupWorkflowRegressionGateway(t, nil, nil)
	defer cleanup()

	// Script logs normally to stderr and removes HOXI_WF_RESULT_PATH is impossible
	// because harness already popped it; instead test exit(0) via os._exit(0)
	// after log() so runErr == nil and result file is absent.
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      11,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "hoxi_run_workflow",
			"arguments": map[string]any{
				"script": strings.Join([]string{
					`import os`,
					`log("NORMAL_PROGRESS_LINE_NOT_AN_ERROR")`,
					`os._exit(0)`,
				}, "\n"),
			},
		},
	})
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5495"+workflowMCPPath, strings.NewReader(string(body)))
	req.Host = "127.0.0.1:5495"
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", authHdr)
	w := httptest.NewRecorder()
	g.mux.ServeHTTP(w, req)

	var resp struct {
		Result struct {
			StructuredContent map[string]any `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	errStr, _ := resp.Result.StructuredContent["error"].(string)
	if strings.Contains(errStr, "NORMAL_PROGRESS_LINE_NOT_AN_ERROR") {
		t.Fatalf("runErr==nil must NEVER treat stderr log() as error, got %q", errStr)
	}
	if !strings.Contains(errStr, "exited without structured output") {
		t.Fatalf("expected explicit missing-output error, got %q", errStr)
	}
}

func TestWorkflowSIGTERMGraceWindowFlushesPartialResultAndLogs(t *testing.T) {
	g, _, _, authHdr, cleanup := setupWorkflowRegressionGateway(t, nil, nil)
	defer cleanup()

	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      12,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "hoxi_run_workflow",
			"arguments": map[string]any{
				"timeoutSeconds": 1,
				"script": strings.Join([]string{
					`result = {"completed": 3, "checkpoint": "batch-3"}`,
					`log("flushed-before-sigterm")`,
					`time.sleep(10)`,
				}, "\n"),
			},
		},
	})
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5495"+workflowMCPPath, strings.NewReader(string(body)))
	req.Host = "127.0.0.1:5495"
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", authHdr)
	w := httptest.NewRecorder()
	g.mux.ServeHTTP(w, req)

	var resp struct {
		Result struct {
			IsError           bool           `json:"isError"`
			StructuredContent map[string]any `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v (raw=%s)", err, w.Body.String())
	}
	sc := resp.Result.StructuredContent
	if !resp.Result.IsError || sc["ok"] != false {
		t.Fatalf("expected timeout failure, got %s", w.Body.String())
	}
	errStr, _ := sc["error"].(string)
	if !strings.Contains(errStr, "timed out after 1s") {
		t.Fatalf("expected structured timeout error, got %q", errStr)
	}
	resMap, _ := sc["result"].(map[string]any)
	if resMap["checkpoint"] != "batch-3" {
		t.Fatalf("expected graceful SIGTERM handler to flush partial result, got %+v", sc["result"])
	}
}

func TestWorkflowExternalCLIApprovalTimeoutCancelsPendingAndEmitsSSEProgress(t *testing.T) {
	origCap := workflowExternalCLIApprovalWaitCap
	origWall := workflowExternalCLIWallBudget
	origHB := workflowProgressHeartbeatInterval
	workflowExternalCLIApprovalWaitCap = 220 * time.Millisecond
	workflowExternalCLIWallBudget = 5 * time.Second
	workflowProgressHeartbeatInterval = 60 * time.Millisecond
	t.Cleanup(func() {
		workflowExternalCLIApprovalWaitCap = origCap
		workflowExternalCLIWallBudget = origWall
		workflowProgressHeartbeatInterval = origHB
	})

	g, runnerSvc, rec, authHdr, cleanup := setupWorkflowRegressionGateway(t, []map[string]any{
		{"name": "store_catalog_list", "description": "List catalog", "annotations": map[string]any{"readOnlyHint": true}},
		{"name": "store_media_update", "description": "Update live media"},
	}, func(name string, _ map[string]any) map[string]any {
		return map[string]any{"items": 2}
	})
	defer cleanup()

	// Verify tools/list description documents 3-minute chunking guidance.
	listBody, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": map[string]any{}})
	listReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5495"+workflowMCPPath, strings.NewReader(string(listBody)))
	listReq.Host = "127.0.0.1:5495"
	listReq.RemoteAddr = "127.0.0.1:12345"
	listReq.Header.Set("Content-Type", "application/json")
	listReq.Header.Set("Authorization", authHdr)
	listW := httptest.NewRecorder()
	g.mux.ServeHTTP(listW, listReq)
	if !strings.Contains(listW.Body.String(), "3 minutes") {
		t.Fatalf("expected tools/list description to mention 3-minute batch guidance, got %s", listW.Body.String())
	}

	events, unsub := runnerSvc.Subscribe(rec.ID)
	defer unsub()

	sawTimeoutReplied := make(chan bool, 1)
	go func() {
		deadline := time.After(4 * time.Second)
		for {
			select {
			case ev := <-events:
				if ev.Type == "permission.replied" && ev.Properties["source"] == "timeout" {
					sawTimeoutReplied <- true
					return
				}
			case <-deadline:
				sawTimeoutReplied <- false
				return
			}
		}
	}()

	callBody, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      20,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "hoxi_run_workflow",
			"_meta": map[string]any{
				"progressToken": "prog_tok_42",
			},
			"arguments": map[string]any{
				"script": strings.Join([]string{
					`log("preflight ok")`,
					`call_tool("store_catalog_list")`,
					`log("calling approval-gated tool")`,
					`call_tool("store_media_update", id=1)`,
				}, "\n"),
			},
		},
	})
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5495"+workflowMCPPath, strings.NewReader(string(callBody)))
	req.Host = "127.0.0.1:5495"
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", authHdr)
	w := httptest.NewRecorder()
	g.mux.ServeHTTP(w, req)

	if !<-sawTimeoutReplied {
		t.Fatal("expected pending approval to be cleanly cancelled with source=timeout")
	}
	if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("expected SSE Content-Type when progressToken+Accept set, got %q", ct)
	}
	rawSSE := w.Body.String()
	if !strings.Contains(rawSSE, `"method":"notifications/progress"`) || !strings.Contains(rawSSE, `"prog_tok_42"`) {
		t.Fatalf("expected notifications/progress SSE frames with progressToken, got:\n%s", rawSSE)
	}
	finalPayload := extractMCPJSONBody(w.Header().Get("Content-Type"), w.Body.Bytes())
	var rpcResp struct {
		Result struct {
			IsError           bool           `json:"isError"`
			StructuredContent map[string]any `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(finalPayload, &rpcResp); err != nil {
		t.Fatalf("decode final SSE RPC response: %v (raw=%s)", err, string(finalPayload))
	}
	sc := rpcResp.Result.StructuredContent
	if !rpcResp.Result.IsError || sc["ok"] != false {
		t.Fatalf("expected ok=false on approval timeout, got %+v", sc)
	}
	if sc["status"] != "approval_timed_out" {
		t.Fatalf("expected status=approval_timed_out, got %+v", sc)
	}
	calls, _ := sc["toolCalls"].([]any)
	if len(calls) < 2 {
		t.Fatalf("expected completed toolCalls (list + timed-out update) to be preserved, got %+v", calls)
	}
	logs, _ := sc["logs"].([]any)
	if len(logs) < 2 {
		t.Fatalf("expected completed logs to be preserved, got %+v", logs)
	}
}

// Exercise the Windows cancellation protocol with the real Python harness on
// every platform, without relying on SIGTERM or timing interpreter startup.
func TestWorkflowCancelMarkerPreservesPartialResult(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	path := filepath.Join(t.TempDir(), "result.json")
	cmd := subproc.CommandContext(ctx, "python3", "-u", "-c", workflowPythonHarness)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOXI_WF_RESULT_PATH=" + path, "HOXI_WF_TOKEN=test", "HOXI_WF_URL=http://127.0.0.1/"}
	cmd.Stdin = strings.NewReader("result = {'count': 7}\nlog('checkpoint')\ntime.sleep(30)")
	configureWorkflowCancelMarker(cmd, path)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(stderr)
	ready := scanner.Scan() && scanner.Text() == "checkpoint"
	cancel()
	if err := cmd.Wait(); !ready || err == nil {
		t.Fatalf("expected interruption after checkpoint: ready=%v err=%v", ready, err)
	}
	out, ok, _ := readWorkflowResultFile("ses_cancel", path, ctx.Err())
	result, _ := out["result"].(map[string]any)
	if !ok || out["ok"] != false || result["count"] != float64(7) || strings.Join(extractStringSlice(out["logs"]), "") != "checkpoint" {
		t.Fatalf("missing partial result or logs: %+v", out)
	}
}

func TestDurableWorkflowRPCDetachesWithoutCancellingWorker(t *testing.T) {
	orig := workflowExternalCLIWallBudget
	workflowExternalCLIWallBudget = 150 * time.Millisecond
	t.Cleanup(func() { workflowExternalCLIWallBudget = orig })
	g, _, rec, auth, cleanup := setupWorkflowRegressionGateway(t, nil, nil)
	defer cleanup()
	defer g.closeDurableWorkflows()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	body := `{"jsonrpc":"2.0","id":23,"method":"tools/call","params":{"name":"hoxi_run_workflow","arguments":{"durable":true,"script":"time.sleep(0.5)\nresult = 'complete'"}}}`
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:5495"+workflowMCPPath, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", auth)
	w := httptest.NewRecorder()
	g.mux.ServeHTTP(w, req)
	cancel() // the HTTP request is gone, not the durable job
	var resp struct {
		Result struct {
			StructuredContent map[string]any `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	payload := resp.Result.StructuredContent
	id, _ := payload["runId"].(string)
	if id == "" || payload["ok"] != true || payload["background"] != true || (payload["status"] != "running" && payload["status"] != "pending") {
		t.Fatalf("expected background receipt: %s", w.Body)
	}
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); {
		run, ok := g.DurableWorkflowStore().Get(id)
		if ok && run.Status.IsTerminal() {
			if run.SessionID != rec.ID || run.Status != workflow.StatusCompleted || run.Result != "complete" {
				t.Fatalf("detached worker failed: %+v", run)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("detached workflow did not finish")
}

func TestDurableWorkflowRPCCancelWhileQueuedDoesNotResume(t *testing.T) {
	g, _, rec, _, cleanup := setupWorkflowRegressionGateway(t, nil, nil)
	defer cleanup()
	defer g.closeDurableWorkflows()
	lock, err := g.StoreLockManager().Acquire(context.Background(), "app", "store", "owner", "test", "test")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	run, err := g.createDurableWorkflow(workflow.CreateRunInput{
		SessionID: rec.ID, Runtime: rec.Runtime, Directory: rec.ProjectDir,
		AppID: "app", StoreID: "store", Script: "result = 'should not run'",
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan map[string]any, 1)
	go func() {
		done <- g.waitDurableWorkflowMCP(ctx, &workflowMCPGrant{runtime: rec.Runtime}, run.ID)
	}()
	for {
		g.durableWorkflow.mu.Lock()
		active := g.durableWorkflow.activeRuns[run.ID] != nil
		g.durableWorkflow.mu.Unlock()
		if active {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("worker never entered lock queue")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	if resp := <-done; resp["isError"] != true {
		t.Fatalf("cancelled RPC reported success: %v", resp)
	}
	stored, _ := g.DurableWorkflowStore().Get(run.ID)
	if stored.Status != workflow.StatusCancelled || len(g.DurableWorkflowStore().PlanStartupRecovery().AutoResume) != 0 {
		t.Fatalf("cancelled request left resumable run: %s", stored.Status)
	}
}

func TestWorkflowBackgroundRecoveryHasNoExternalRPCDeadline(t *testing.T) {
	orig := workflowExternalCLIWallBudget
	workflowExternalCLIWallBudget = 100 * time.Millisecond
	t.Cleanup(func() { workflowExternalCLIWallBudget = orig })
	g, _, rec, _, cleanup := setupWorkflowRegressionGateway(t, nil, nil)
	defer cleanup()
	defer g.closeDurableWorkflows()
	in := workflow.CreateRunInput{Directory: rec.ProjectDir, SessionID: rec.ID, Runtime: string(runner.RuntimeAntigravity),
		TimeoutSeconds: 5, Script: "time.sleep(0.25)\nresult = 'finished'"}
	run, err := g.DurableWorkflowStore().Create(in)
	if err != nil {
		t.Fatal(err)
	}
	g.RecoverDurableWorkflows(context.Background())
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); {
		current, _ := g.DurableWorkflowStore().Get(run.ID)
		if current.Status.IsTerminal() {
			if current.Status != workflow.StatusCompleted || current.Result != "finished" {
				t.Fatalf("background recovery inherited RPC deadline: %s %s", current.Status, current.Error)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("background workflow did not finish")
}

func TestWorkflowExternalCLIWallClockBudgetFlushesPartialResult(t *testing.T) {
	origWall := workflowExternalCLIWallBudget
	workflowExternalCLIWallBudget = 1200 * time.Millisecond
	t.Cleanup(func() {
		workflowExternalCLIWallBudget = origWall
	})

	g, _, _, authHdr, cleanup := setupWorkflowRegressionGateway(t, []map[string]any{
		{"name": "store_catalog_list", "description": "List catalog", "annotations": map[string]any{"readOnlyHint": true}},
	}, func(string, map[string]any) map[string]any {
		return map[string]any{"items": 1}
	})
	defer cleanup()

	script := strings.Join([]string{
		`import time`,
		`log("batch-step-1")`,
		`call_tool("store_catalog_list")`,
		`result = {"completedBatches": 1}`,
		`time.sleep(10)`,
	}, "\n")
	callBody, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      21,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "hoxi_run_workflow",
			"arguments": map[string]any{
				"script":         script,
				"timeoutSeconds": 60,
			},
		},
	})
	start := time.Now()
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5495"+workflowMCPPath, strings.NewReader(string(callBody)))
	req.Host = "127.0.0.1:5495"
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", authHdr)
	w := httptest.NewRecorder()
	g.mux.ServeHTTP(w, req)
	elapsed := time.Since(start)
	if elapsed > 6*time.Second {
		t.Fatalf("expected external CLI wall budget to terminate well before timeoutSeconds=60, took %v", elapsed)
	}

	var resp struct {
		Result struct {
			IsError           bool           `json:"isError"`
			StructuredContent map[string]any `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v (raw=%s)", err, w.Body.String())
	}
	sc := resp.Result.StructuredContent
	if !resp.Result.IsError || sc["ok"] != false || sc["status"] != "wall_budget_exceeded" {
		t.Fatalf("expected wall_budget_exceeded structured error, got %+v", sc)
	}
	resMap, _ := sc["result"].(map[string]any)
	if resMap["completedBatches"] != float64(1) {
		t.Fatalf("expected flushed partial result before outer MCP timeout, got %+v", sc["result"])
	}
}
