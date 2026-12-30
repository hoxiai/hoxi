package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/runner"
	"github.com/hoxiai/hoxi/internal/statusbar"
	"github.com/hoxiai/hoxi/internal/workflow"
	"github.com/hoxiai/hoxi/internal/worktree"
)

func TestDurableWorkflowInterruptedByRestartPreservesResumableRunIDsAndOneClickResume(t *testing.T) {
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	wsDir := t.TempDir()

	makeStack := func(port string) (*runner.Service, *Gateway) {
		rSvc := runner.NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
		gw := NewExtensionTestGateway(wsDir, rSvc, nil)
		gw.SetWSBaseURL("ws://127.0.0.1:" + port)
		gw.SetGatewayToken("tok_" + port)
		gw.initDurableWorkflows()
		rSvc.RegisterRoutes(gw.mux)
		gw.mux.HandleFunc(workflowMCPPath, gw.handleWorkflowMCP)
		gw.registerDurableWorkflowRoutes()
		return rSvc, gw
	}

	// Process #1: start a long-running confirm-policy durable workflow, then shut
	// down cleanly while it is still executing.
	runner1, gw1 := makeStack("5491")
	sess1, _, err := runner1.CreateSession(runner.CreateSessionRequest{
		Title:     "Restart Resumable Durable Workflow",
		Directory: wsDir,
		Runtime:   string(runner.RuntimeAntigravity),
	}, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Script sleeps briefly on first pass (so shutdown interrupts it while running),
	// and completes immediately once resumed after restart when checkpoint["resumed_pass"] is set.
	script := `
import time
if checkpoint.get("phase") != "started":
    checkpoint_set("phase", "started")
    time.sleep(5)
result = {"status": "done", "phase": checkpoint.get("phase")}
`
	run, err := gw1.StartDurableWorkflow(context.Background(), workflow.CreateRunInput{
		SessionID:      sess1.ID,
		Directory:      wsDir,
		Script:         script,
		ResumePolicy:   workflow.ResumePolicyConfirm,
		TimeoutSeconds: 30,
	}, false)
	if err != nil {
		t.Fatalf("StartDurableWorkflow: %v", err)
	}

	// Wait until the workflow has written checkpoint["phase"] == "started" and is StatusRunning.
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		cur, ok := gw1.DurableWorkflowStore().Get(run.ID)
		if ok && cur.Status == workflow.StatusRunning && cur.Checkpoint["phase"] == "started" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	beforeClose, ok := gw1.DurableWorkflowStore().Get(run.ID)
	if !ok || beforeClose.Status != workflow.StatusRunning || beforeClose.Checkpoint["phase"] != "started" {
		t.Fatalf("expected running workflow with checkpoint before restart, got ok=%v run=%+v", ok, beforeClose)
	}

	// Simulate daemon restart shutdown: must NOT mark the interrupted run as StatusFailed!
	gw1.closeDurableWorkflows()
	runner1.CloseAll()

	afterClose, ok := gw1.DurableWorkflowStore().Get(run.ID)
	if !ok {
		t.Fatal("expected durable workflow record on disk after shutdown")
	}
	if afterClose.Status.IsTerminal() {
		t.Fatalf("interrupted durable workflow must NOT be marked terminal on shutdown, got status=%q err=%q", afterClose.Status, afterClose.Error)
	}

	// Process #2: fresh gateway loads persisted durable store and runs startup recovery.
	runner2, gw2 := makeStack("5492")
	defer func() {
		gw2.closeDurableWorkflows()
		runner2.CloseAll()
	}()
	gw2.RecoverDurableWorkflows(context.Background())

	// 1. GET /api/hoxi/workflows/runs?sessionId=... exposes resumableRunIds + recovery metadata.
	reqRuns := localRequest(http.MethodGet, "/api/hoxi/workflows/runs?sessionId="+sess1.ID, nil)
	reqRuns.Header.Set(gatewayTokenHeader, "tok_5492")
	recRuns := httptest.NewRecorder()
	gw2.mux.ServeHTTP(recRuns, reqRuns)
	if recRuns.Code != http.StatusOK {
		t.Fatalf("GET /api/hoxi/workflows/runs failed: %d %s", recRuns.Code, recRuns.Body.String())
	}
	var runsPayload struct {
		Runs            []workflow.RunRecord      `json:"runs"`
		ResumableRunIDs []string                  `json:"resumableRunIds"`
		Recovery        workflow.RecoveryMetadata `json:"recovery"`
	}
	if err := json.Unmarshal(recRuns.Body.Bytes(), &runsPayload); err != nil {
		t.Fatalf("decode runs payload: %v", err)
	}
	if len(runsPayload.ResumableRunIDs) != 1 || runsPayload.ResumableRunIDs[0] != run.ID {
		t.Fatalf("expected resumableRunIds=[%s], got %+v (recovery=%+v)", run.ID, runsPayload.ResumableRunIDs, runsPayload.Recovery)
	}
	if len(runsPayload.Recovery.NeedsConfirmIDs) != 1 || runsPayload.Recovery.NeedsConfirmIDs[0] != run.ID {
		t.Fatalf("expected recovery.needsConfirmIds=[%s], got %+v", run.ID, runsPayload.Recovery)
	}

	// 2. hoxi_policy_status MCP tool also surfaces resumableRunIds for the session.
	rec2, _ := runner2.Store().Meta(sess1.ID)
	entry2, cleanup2 := gw2.issueWorkflowMCPEntry(rec2, "build", "msg_rec")
	defer cleanup2()
	authHdr2 := entry2["headers"].(map[string]string)["Authorization"]

	policyRPC := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      runner.BuiltInPolicyStatusMCPToolName,
			"arguments": map[string]any{},
		},
	}
	rawRPC, _ := json.Marshal(policyRPC)
	reqPolicy := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5492"+workflowMCPPath, bytes.NewReader(rawRPC))
	reqPolicy.Host = "127.0.0.1:5492"
	reqPolicy.RemoteAddr = "127.0.0.1:12345"
	reqPolicy.Header.Set("Content-Type", "application/json")
	reqPolicy.Header.Set("Authorization", authHdr2)
	recPolicy := httptest.NewRecorder()
	gw2.mux.ServeHTTP(recPolicy, reqPolicy)
	if recPolicy.Code != http.StatusOK || !strings.Contains(recPolicy.Body.String(), run.ID) || !strings.Contains(recPolicy.Body.String(), "resumableRunIds") {
		t.Fatalf("expected hoxi_policy_status to surface resumableRunIds containing %s, got %d %s", run.ID, recPolicy.Code, recPolicy.Body.String())
	}

	// 3. One-click resume via POST /api/hoxi/workflows/runs/<id>/resume finishes cleanly from checkpoint!
	reqResume := localRequest(http.MethodPost, "/api/hoxi/workflows/runs/"+run.ID+"/resume", strings.NewReader(`{"wait":true}`))
	reqResume.Header.Set("Content-Type", "application/json")
	reqResume.Header.Set(gatewayTokenHeader, "tok_5492")
	recResume := httptest.NewRecorder()
	gw2.mux.ServeHTTP(recResume, reqResume)
	if recResume.Code != http.StatusOK {
		t.Fatalf("POST resume failed: %d %s", recResume.Code, recResume.Body.String())
	}
	var resumedResp struct {
		OK  bool               `json:"ok"`
		Run workflow.RunRecord `json:"run"`
	}
	if err := json.Unmarshal(recResume.Body.Bytes(), &resumedResp); err != nil {
		t.Fatalf("decode resume resp: %v", err)
	}
	if !resumedResp.OK || resumedResp.Run.Status != workflow.StatusCompleted {
		t.Fatalf("expected resumed durable workflow to complete from checkpoint, got %+v", resumedResp)
	}

	// After completion, resumableRunIds is now empty!
	if rem := gw2.DurableWorkflowStore().ResumableRunIDs(sess1.ID); len(rem) != 0 {
		t.Fatalf("expected 0 resumableRunIds after completion, got %+v", rem)
	}
}
