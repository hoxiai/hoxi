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

	"github.com/hoxiai/hoxi/internal/runner"
	"github.com/hoxiai/hoxi/internal/statusbar"
	"github.com/hoxiai/hoxi/internal/worktree"
)

func TestWorkflowBatchToolsPolicyAndAlwaysApproval(t *testing.T) {
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	wsDir := t.TempDir()

	runnerSvc := runner.NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
	t.Cleanup(runnerSvc.CloseAll)
	info, _, err := runnerSvc.CreateSession(runner.CreateSessionRequest{
		Title:     "Store Batch Policy Verification",
		Directory: wsDir,
		Runtime:   string(runner.RuntimeAntigravity),
	}, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	mux := http.NewServeMux()
	runnerSvc.RegisterRoutes(mux)

	batchTools := []runner.WorkflowToolMetadata{
		{Server: "store-mcp", Name: "store_product_batch_patch", Description: "Batch patch products"},
		{Server: "store-mcp", Name: "store_product_seo_batch_update", Description: "Batch update product SEO"},
		{Server: "store-mcp", Name: "store_media_mirror_external", Description: "Mirror external media URLs"},
		{Server: "store-mcp", Name: "store_translation_batch_start", Description: "Start batch translation job"},
	}
	hardDeniedTools := []runner.WorkflowToolMetadata{
		{Server: "store-mcp", Name: "store_product_publish", Description: "Publish product live"},
		{Server: "store-mcp", Name: "store_media_delete", Description: "Delete media asset"},
	}
	catalog := append(append([]runner.WorkflowToolMetadata(nil), batchTools...), hardDeniedTools...)

	// 1. Before approval: batch tools require approval (NOT hard-denied),
	//    while publish/delete are hard-denied (Allowed=false, RequiresApproval=false).
	for _, meta := range batchTools {
		d := runnerSvc.EvaluateWorkflowToolCall(info.ID, "build", meta, map[string]any{"batch": true})
		if d.Allowed || !d.RequiresApproval || d.Classification != "approval-required" {
			t.Fatalf("expected RequiresApproval=true for %s before approval, got %+v", meta.Name, d)
		}
	}
	for _, meta := range hardDeniedTools {
		d := runnerSvc.EvaluateWorkflowToolCall(info.ID, "build", meta, map[string]any{"id": 1})
		if d.Allowed || d.RequiresApproval || d.Classification != "denied" {
			t.Fatalf("expected hard-deny (Allowed=false, RequiresApproval=false) for %s, got %+v", meta.Name, d)
		}
	}

	// Verify catalog filters match policy before approval.
	allowedBefore := runnerSvc.FilterWorkflowAllowedTools(info.ID, "build", catalog)
	if len(allowedBefore) != 0 {
		t.Fatalf("expected 0 auto-allowed tools before approval, got %+v", allowedBefore)
	}
	gatedBefore := runnerSvc.FilterWorkflowApprovalGatedTools(info.ID, "build", catalog)
	if len(gatedBefore) != len(batchTools) {
		t.Fatalf("expected all %d batch tools in approval-gated list (and none of publish/delete), got %+v", len(batchTools), gatedBefore)
	}

	// 2. Plan mode and unattended mode deny batch tools without prompting.
	for _, meta := range batchTools {
		dp := runnerSvc.EvaluateWorkflowToolCall(info.ID, "plan", meta, nil)
		if dp.Allowed || dp.RequiresApproval {
			t.Fatalf("plan mode must deny %s without prompting, got %+v", meta.Name, dp)
		}
	}
	if _, err := runnerSvc.UpdateApprovalPolicy(runner.ApprovalPolicy{Mode: runner.ApprovalModeUnattended}); err != nil {
		t.Fatal(err)
	}
	for _, meta := range batchTools {
		du := runnerSvc.EvaluateWorkflowToolCall(info.ID, "build", meta, nil)
		if du.Allowed || du.RequiresApproval {
			t.Fatalf("unattended mode must deny %s without prompting, got %+v", meta.Name, du)
		}
	}
	if _, err := runnerSvc.UpdateApprovalPolicy(runner.ApprovalPolicy{Mode: runner.ApprovalModeAuto}); err != nil {
		t.Fatal(err)
	}

	// 3. Grant "always" session approval for each batch tool via unified permission gate.
	events, unsub := runnerSvc.Subscribe(info.ID)
	defer unsub()

	stopApprover := make(chan struct{})
	approverDone := make(chan struct{})
	go func() {
		defer close(approverDone)
		for {
			select {
			case <-stopApprover:
				return
			case ev := <-events:
				if ev.Type != "permission.asked" {
					continue
				}
				pid, _ := ev.Properties["id"].(string)
				if pid == "" {
					continue
				}
				req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/hoxi/permission/"+pid+"/reply", strings.NewReader(`{"reply":"always"}`))
				req.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				mux.ServeHTTP(w, req)
			}
		}
	}()

	for _, meta := range batchTools {
		ok, sessionGranted, reason := runnerSvc.RequestWorkflowToolApproval(
			context.Background(),
			info.ID,
			string(runner.RuntimeAntigravity),
			"build",
			"msg_batch_approve",
			meta,
			map[string]any{"batch": true},
		)
		if !ok || !sessionGranted || reason != "" {
			t.Fatalf("expected always approval grant for %s, got ok=%v sessionGranted=%v reason=%q", meta.Name, ok, sessionGranted, reason)
		}
		// Subsequent evaluation must be Allowed=true (session-authorized).
		after := runnerSvc.EvaluateWorkflowToolCall(info.ID, "build", meta, map[string]any{"batch": true})
		if !after.Allowed || after.RequiresApproval || after.Classification != "session-authorized" {
			t.Fatalf("expected Allowed=true (session-authorized) for %s after always grant, got %+v", meta.Name, after)
		}
	}

	// 4. Hard-denied tools remain hard-denied even after approvals and never prompt.
	for _, meta := range hardDeniedTools {
		after := runnerSvc.EvaluateWorkflowToolCall(info.ID, "build", meta, map[string]any{"id": 1})
		if after.Allowed || after.RequiresApproval || after.Classification != "denied" {
			t.Fatalf("expected %s to remain hard-denied, got %+v", meta.Name, after)
		}
		ok, sessionGranted, _ := runnerSvc.RequestWorkflowToolApproval(
			context.Background(),
			info.ID,
			string(runner.RuntimeAntigravity),
			"build",
			"msg_hard_deny",
			meta,
			map[string]any{"id": 1},
		)
		if ok || sessionGranted {
			t.Fatalf("hard-denied tool %s must never be approvable inside workflow", meta.Name)
		}
	}

	allowedAfter := runnerSvc.FilterWorkflowAllowedTools(info.ID, "build", catalog)
	if len(allowedAfter) != len(batchTools) {
		t.Fatalf("expected all %d granted batch tools in allowed list, got %+v", len(batchTools), allowedAfter)
	}

	close(stopApprover)
	<-approverDone
}

func TestWorkflowRunRecoversTransparentlyFromMCPRateLimit(t *testing.T) {
	mu, waits := installMockWorkflowRateLimitSleep(t)
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	wsDir := t.TempDir()

	var calls atomic.Int32
	storeMCP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
						{"name": "store_product_save_draft", "description": "Save product draft"},
					},
				},
			})
		case "tools/call":
			if calls.Add(1) == 1 {
				w.Header().Set("Retry-After", "2")
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"error": map[string]any{
						"code":    -32005,
						"message": "MCP write request rate limit exceeded",
						"data": map[string]any{
							"errorCode":         "RATE_LIMITED",
							"retryAfterSeconds": 2,
						},
					},
				})
				return
			}
			writeMCPSuccessResponse(w, map[string]any{"draftId": 42, "sku": rpc.Params.Arguments["sku"]})
		}
	}))
	defer storeMCP.Close()

	runnerSvc := runner.NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
	t.Cleanup(runnerSvc.CloseAll)
	info, _, err := runnerSvc.CreateSession(runner.CreateSessionRequest{
		Title:     "Workflow End-to-End Rate Limit Test",
		Directory: wsDir,
		Runtime:   string(runner.RuntimeAntigravity),
	}, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	rec, _ := runnerSvc.Store().Meta(info.ID)

	g := NewExtensionTestGateway(wsDir, runnerSvc, nil)
	g.SetWSBaseURL("ws://127.0.0.1:5499")
	g.SetGatewayToken("tok_gw_rl_e2e")
	g.mux.HandleFunc(workflowMCPPath, g.handleWorkflowMCP)
	g.SetConfiguredMCPResolver(func(string) map[string]any {
		return map[string]any{
			"store-mcp": map[string]any{"type": "remote", "url": storeMCP.URL, "enabled": true},
		}
	})

	entry, cleanup := g.issueWorkflowMCPEntry(rec, "build", "msg_rl_e2e")
	defer cleanup()
	authHdr := entry["headers"].(map[string]string)["Authorization"]

	callPayload, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name": runner.BuiltInWorkflowMCPToolName,
			"arguments": map[string]any{
				"script": `result = call_tool("store_product_save_draft", sku="SKU-42")`,
			},
		},
	})
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5499"+workflowMCPPath, strings.NewReader(string(callPayload)))
	req.Host = "127.0.0.1:5499"
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", authHdr)
	w := httptest.NewRecorder()
	g.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", w.Code, w.Body.String())
	}
	var rpcResp struct {
		Result struct {
			IsError           bool           `json:"isError"`
			StructuredContent map[string]any `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &rpcResp); err != nil {
		t.Fatalf("unmarshal: %v (raw=%s)", err, w.Body.String())
	}
	if rpcResp.Result.IsError {
		t.Fatalf("expected workflow call to succeed after automatic backoff, got: %+v", rpcResp.Result.StructuredContent)
	}
	resMap, _ := rpcResp.Result.StructuredContent["result"].(map[string]any)
	if resMap["draftId"] != float64(42) || resMap["sku"] != "SKU-42" {
		t.Fatalf("unexpected workflow result: %+v", resMap)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("expected 2 MCP calls (rate-limited then succeeded), got %d", got)
	}
	mu.Lock()
	gotWaits := append([]time.Duration(nil), (*waits)...)
	mu.Unlock()
	if len(gotWaits) != 1 || gotWaits[0] != 2*time.Second {
		t.Fatalf("expected 1 backoff wait of 2s, got %v", gotWaits)
	}
}
