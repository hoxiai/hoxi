package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/runner"
	"github.com/hoxiai/hoxi/internal/statusbar"
	"github.com/hoxiai/hoxi/internal/worktree"
)

func TestWorkflowApprovalWaitExcludedFromTimeoutAndPartialLogsReturned(t *testing.T) {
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
				"result": map[string]any{
					"tools": []map[string]any{
						{"name": "store_changeset_save", "description": "Save changeset draft"},
					},
				},
			})
		case "tools/call":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc.ID,
				"result": map[string]any{
					"isError": false,
					"content": []map[string]any{{"type": "text", "text": `{"changesetKey":"cs_test_123"}`}},
				},
			})
		}
	}))
	defer remoteMCP.Close()

	runnerSvc := runner.NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
	t.Cleanup(runnerSvc.CloseAll)
	info, _, err := runnerSvc.CreateSession(runner.CreateSessionRequest{
		Title:     "Workflow Approval Timeout Test",
		Directory: wsDir,
		Runtime:   string(runner.RuntimeAntigravity),
	}, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	rec, _ := runnerSvc.Store().Meta(info.ID)

	g := NewExtensionTestGateway(wsDir, runnerSvc, nil)
	g.SetWSBaseURL("ws://127.0.0.1:5494")
	g.SetGatewayToken("tok_gw_timeout")
	runnerSvc.RegisterRoutes(g.mux)
	g.mux.HandleFunc(workflowMCPPath, g.handleWorkflowMCP)
	g.SetConfiguredMCPResolver(func(string) map[string]any {
		return map[string]any{
			"store-mcp": map[string]any{"type": "remote", "url": remoteMCP.URL, "enabled": true},
		}
	})

	entry, cleanup := g.issueWorkflowMCPEntry(rec, "build", "msg_timeout_1")
	defer cleanup()
	authHdr := entry["headers"].(map[string]string)["Authorization"]

	// 1. Approval wait (2.2s) longer than workflow timeoutSeconds (2s) must NOT kill the workflow.
	events, unsub := runnerSvc.Subscribe(rec.ID)
	defer unsub()

	doneApprover := make(chan struct{})
	go func() {
		defer close(doneApprover)
		deadline := time.After(8 * time.Second)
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
				// Wait longer than timeoutSeconds=2 before approving to prove approval wait is paused.
				time.Sleep(2200 * time.Millisecond)
				replyReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5494/api/hoxi/permission/"+pid+"/reply", strings.NewReader(`{"reply":"once"}`))
				replyReq.Header.Set("Content-Type", "application/json")
				replyW := httptest.NewRecorder()
				g.mux.ServeHTTP(replyW, replyReq)
				return
			case <-deadline:
				return
			}
		}
	}()

	callBody, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "hoxi_run_workflow",
			"arguments": map[string]any{
				"timeoutSeconds": 2,
				"script": strings.Join([]string{
					`log("starting save")`,
					`res = call_tool("store_changeset_save", summary="hero")`,
					`log("saved " + res["changesetKey"])`,
					`result = res`,
				}, "\n"),
			},
		},
	})
	callReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5494"+workflowMCPPath, strings.NewReader(string(callBody)))
	callReq.Host = "127.0.0.1:5494"
	callReq.RemoteAddr = "127.0.0.1:12345"
	callReq.Header.Set("Content-Type", "application/json")
	callReq.Header.Set("Authorization", authHdr)
	callW := httptest.NewRecorder()
	g.mux.ServeHTTP(callW, callReq)
	<-doneApprover

	var rpcResp struct {
		Result struct {
			IsError           bool           `json:"isError"`
			StructuredContent map[string]any `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(callW.Body.Bytes(), &rpcResp); err != nil {
		t.Fatalf("decode approval workflow response: %v (raw=%s)", err, callW.Body.String())
	}
	if rpcResp.Result.IsError || rpcResp.Result.StructuredContent["ok"] != true {
		t.Fatalf("workflow should succeed despite 2.2s approval wait > 2s timeout, got: %s", callW.Body.String())
	}
	resObj, _ := rpcResp.Result.StructuredContent["result"].(map[string]any)
	if resObj["changesetKey"] != "cs_test_123" {
		t.Fatalf("unexpected workflow result: %+v", resObj)
	}

	// 2. Genuine active execution timeout must still terminate AND return flushed partial logs.
	timeoutBody, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "hoxi_run_workflow",
			"arguments": map[string]any{
				"timeoutSeconds": 1,
				"script": strings.Join([]string{
					`log("checkpoint changesetKey=cs_partial_999")`,
					`time.sleep(5)`,
				}, "\n"),
			},
		},
	})
	toReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5494"+workflowMCPPath, strings.NewReader(string(timeoutBody)))
	toReq.Host = "127.0.0.1:5494"
	toReq.RemoteAddr = "127.0.0.1:12345"
	toReq.Header.Set("Content-Type", "application/json")
	toReq.Header.Set("Authorization", authHdr)
	toW := httptest.NewRecorder()
	g.mux.ServeHTTP(toW, toReq)

	var toResp struct {
		Result struct {
			IsError           bool           `json:"isError"`
			StructuredContent map[string]any `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(toW.Body.Bytes(), &toResp); err != nil {
		t.Fatalf("decode timeout workflow response: %v", err)
	}
	if !toResp.Result.IsError || toResp.Result.StructuredContent["ok"] != false {
		t.Fatalf("expected active execution timeout error, got: %s", toW.Body.String())
	}
	errStr, _ := toResp.Result.StructuredContent["error"].(string)
	if !strings.Contains(errStr, "timed out after 1s") {
		t.Fatalf("expected clear timeout error message, got %q", errStr)
	}
	rawLogs, _ := toResp.Result.StructuredContent["logs"].([]any)
	foundCheckpoint := false
	for _, entry := range rawLogs {
		if s, ok := entry.(string); ok && strings.Contains(s, "cs_partial_999") {
			foundCheckpoint = true
			break
		}
	}
	if !foundCheckpoint {
		t.Fatalf("expected flushed partial logs to preserve checkpoint on timeout, got logs=%+v", rawLogs)
	}
}
