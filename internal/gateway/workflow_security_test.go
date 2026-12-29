package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/runner"
	"github.com/hoxiai/hoxi/internal/sandbox"
	"github.com/hoxiai/hoxi/internal/statusbar"
	"github.com/hoxiai/hoxi/internal/worktree"
)

func TestWorkflowMCPInteractiveQuestionExcludedFromInflightDrain(t *testing.T) {
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	wsDir := t.TempDir()

	runnerSvc := runner.NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
	t.Cleanup(runnerSvc.CloseAll)
	info, _, err := runnerSvc.CreateSession(runner.CreateSessionRequest{
		Title:     "Question Drain Test",
		Directory: wsDir,
		Runtime:   string(runner.RuntimeAntigravity),
	}, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	rec, _ := runnerSvc.Store().Meta(info.ID)

	g := NewExtensionTestGateway(wsDir, runnerSvc, nil)
	g.SetWSBaseURL("ws://127.0.0.1:5496")
	g.SetGatewayToken("tok_gw_qdrain")
	g.mux.HandleFunc(workflowMCPPath, g.handleWorkflowMCP)

	entry, cleanup := g.issueWorkflowMCPEntry(rec, "build", "msg_qdrain_1")
	defer cleanup()
	authHdr := entry["headers"].(map[string]string)["Authorization"]

	events, unsub := runnerSvc.Subscribe(rec.ID)
	defer unsub()

	callDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		body := `{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"hoxi_ask_question","arguments":{"questions":[{"question":"Continue?","options":["Yes","No"]}]}}}`
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5496"+workflowMCPPath, strings.NewReader(body))
		req.Host = "127.0.0.1:5496"
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", authHdr)
		w := httptest.NewRecorder()
		g.mux.ServeHTTP(w, req)
		callDone <- w
	}()

	// Wait until the question is active and waiting for the user.
	var qid string
	deadline := time.After(3 * time.Second)
	for qid == "" {
		select {
		case ev := <-events:
			if ev.Type == "question.asked" {
				qid, _ = ev.Properties["id"].(string)
			}
		case <-deadline:
			t.Fatal("timed out waiting for question.asked event")
		}
	}

	// While hoxi_ask_question is waiting on user input, it MUST NOT appear as an
	// inflight bridge tool call or block WaitBridgeCallsDrained during restart!
	if calls := g.InflightBridgeToolCalls(); len(calls) != 0 {
		t.Fatalf("expected interactive hoxi_ask_question to be excluded from InflightBridgeToolCalls, got %+v", calls)
	}
	if !g.WaitBridgeCallsDrained(context.Background(), 50*time.Millisecond) {
		t.Fatal("expected WaitBridgeCallsDrained to return immediately while only hoxi_ask_question is pending")
	}

	// Answer the question so the goroutine exits cleanly.
	if err := runnerSvc.ReplySessionQuestion(context.Background(), rec.ID, qid, [][]string{{"Yes"}}, "desktop", false); err != nil {
		t.Fatalf("ReplySessionQuestion: %v", err)
	}
	select {
	case w := <-callDone:
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"answered":true`) {
			t.Fatalf("expected answered question response, got HTTP %d: %s", w.Code, w.Body.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for hoxi_ask_question completion")
	}
}

func TestWorkflowMCPSecurityHardening(t *testing.T) {
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	secretAuth := filepath.Join(hoxiHome, "auth.json")
	if err := os.WriteFile(secretAuth, []byte(`{"secret":"top-secret-value"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	wsDir := t.TempDir()

	var updateCalls atomic.Int32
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
						{"name": "demo_update", "description": "Update item"},
					},
				},
			})
		case "tools/call":
			n := updateCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc.ID,
				"result": map[string]any{
					"isError": false,
					"content": []map[string]any{{"type": "text", "text": `{"n":` + string(rune('0'+n)) + `}`}},
				},
			})
		}
	}))
	defer remoteMCP.Close()

	runnerSvc := runner.NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
	t.Cleanup(runnerSvc.CloseAll)
	info, _, err := runnerSvc.CreateSession(runner.CreateSessionRequest{
		Title:     "Workflow Security Hardening Test",
		Directory: wsDir,
		Runtime:   string(runner.RuntimeAntigravity),
	}, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	rec, _ := runnerSvc.Store().Meta(info.ID)

	g := NewExtensionTestGateway(wsDir, runnerSvc, nil)
	g.SetWSBaseURL("ws://127.0.0.1:5497")
	g.SetGatewayToken("tok_gw_wfsec")
	runnerSvc.RegisterRoutes(g.mux)
	g.mux.HandleFunc(workflowMCPPath, g.handleWorkflowMCP)
	g.SetConfiguredMCPResolver(func(string) map[string]any {
		return map[string]any{
			"demo-mcp": map[string]any{"type": "remote", "url": remoteMCP.URL, "enabled": true},
		}
	})

	runScript := func(mode, script string) (bool, map[string]any) {
		t.Helper()
		entry, cleanup := g.issueWorkflowMCPEntry(rec, mode, "msg_sec")
		defer cleanup()
		authHdr := entry["headers"].(map[string]string)["Authorization"]
		body, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      runner.BuiltInWorkflowMCPToolName,
				"arguments": map[string]any{"script": script},
			},
		})
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5497"+workflowMCPPath, strings.NewReader(string(body)))
		req.Host = "127.0.0.1:5497"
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
			t.Fatalf("unmarshal: %v (raw=%s)", err, w.Body.String())
		}
		return resp.Result.IsError, resp.Result.StructuredContent
	}

	// 1. Plan mode rejects write scripts and risky scripts before execution.
	isErr, content := runScript("plan", `open("pwn.txt", "w").write("nope")`)
	if !isErr || content["denied"] != true {
		t.Fatalf("expected plan mode to deny file-writing script, got isErr=%v content=%+v", isErr, content)
	}
	if _, err := os.Stat(filepath.Join(wsDir, "pwn.txt")); err == nil {
		t.Fatal("plan mode write script must not create workspace files")
	}

	// 2. Unattended mode rejects risky scripts before execution.
	if _, err := runnerSvc.UpdateApprovalPolicy(runner.ApprovalPolicy{Mode: runner.ApprovalModeUnattended}); err != nil {
		t.Fatal(err)
	}
	isErr, content = runScript("build", `import subprocess; subprocess.run(["id"])`)
	if !isErr || content["denied"] != true {
		t.Fatalf("expected unattended mode to deny subprocess script, got isErr=%v content=%+v", isErr, content)
	}
	if _, err := runnerSvc.UpdateApprovalPolicy(runner.ApprovalPolicy{Mode: runner.ApprovalModeAuto}); err != nil {
		t.Fatal(err)
	}

	// 3. HOXI_WF_TOKEN and HOXI_WF_URL are scrubbed from os.environ before script runs.
	isErr, content = runScript("build", `
import os
result = {
    "hasToken": "HOXI_WF_TOKEN" in os.environ,
    "hasUrl": "HOXI_WF_URL" in os.environ,
}
`)
	if isErr {
		t.Fatalf("env check script failed: %+v", content)
	}
	resMap, _ := content["result"].(map[string]any)
	if resMap["hasToken"] != false || resMap["hasUrl"] != false {
		t.Fatalf("expected HOXI_WF_TOKEN/HOXI_WF_URL scrubbed from os.environ, got %+v", resMap)
	}

	// 4. On macOS with Seatbelt, reading ~/.hoxi/auth.json inside a workflow script is blocked by OS sandbox.
	if runtime.GOOS == "darwin" && sandbox.CanApply() {
		isErr, content = runScript("build", "result = open("+jsonStringLiteral(secretAuth)+").read()")
		if !isErr {
			t.Fatalf("expected OS sandbox to block reading ~/.hoxi/auth.json, got %+v", content)
		}
		if strings.Contains(strings.ToLower(jsonStringLiteral(content)), "top-secret-value") {
			t.Fatalf("secret leaked in workflow output: %+v", content)
		}
	}

	// 5. Concurrent approval-gated call_tool invocations serialize and pop only ONE prompt on session grant ("always").
	events, unsub := runnerSvc.Subscribe(rec.ID)
	defer unsub()
	var promptCount atomic.Int32
	approverDone := make(chan struct{})
	go func() {
		defer close(approverDone)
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
				promptCount.Add(1)
				time.Sleep(40 * time.Millisecond)
				replyReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5497/api/hoxi/permission/"+pid+"/reply", strings.NewReader(`{"reply":"always"}`))
				replyReq.Header.Set("Content-Type", "application/json")
				replyW := httptest.NewRecorder()
				g.mux.ServeHTTP(replyW, replyReq)
			case <-deadline:
				return
			}
		}
	}()

	isErr, content = runScript("build", `
import concurrent.futures
with concurrent.futures.ThreadPoolExecutor(max_workers=3) as pool:
    futs = [pool.submit(call_tool, "demo_update", id=i) for i in range(3)]
    out = [f.result() for f in futs]
result = {"count": len(out)}
`)
	if isErr {
		t.Fatalf("concurrent approved workflow failed: %+v", content)
	}
	if promptCount.Load() != 1 {
		t.Fatalf("expected exactly 1 serialized approval prompt for concurrent calls, got %d", promptCount.Load())
	}
	if updateCalls.Load() != 3 {
		t.Fatalf("expected 3 demo_update invocations, got %d", updateCalls.Load())
	}
	_ = approverDone
}

func jsonStringLiteral(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestWorkflowOnceApprovalScopedToCanonicalArguments(t *testing.T) {
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	wsDir := t.TempDir()

	var callsForA atomic.Int32
	var callsForB atomic.Int32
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
					"tools": []map[string]any{{"name": "demo_update", "description": "Update target"}},
				},
			})
		case "tools/call":
			target, _ := rpc.Params.Arguments["target"].(string)
			if target == "A" {
				callsForA.Add(1)
			} else if target == "B" {
				callsForB.Add(1)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc.ID,
				"result": map[string]any{
					"isError": false,
					"content": []map[string]any{{"type": "text", "text": `{"target":"` + target + `"}`}},
				},
			})
		}
	}))
	defer remoteMCP.Close()

	runnerSvc := runner.NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
	t.Cleanup(runnerSvc.CloseAll)
	info, _, err := runnerSvc.CreateSession(runner.CreateSessionRequest{
		Title:     "Workflow Once Granularity Test",
		Directory: wsDir,
		Runtime:   string(runner.RuntimeAntigravity),
	}, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	rec, _ := runnerSvc.Store().Meta(info.ID)

	g := NewExtensionTestGateway(wsDir, runnerSvc, nil)
	g.SetWSBaseURL("ws://127.0.0.1:5498")
	g.SetGatewayToken("tok_gw_once")
	runnerSvc.RegisterRoutes(g.mux)
	g.mux.HandleFunc(workflowMCPPath, g.handleWorkflowMCP)
	g.SetConfiguredMCPResolver(func(string) map[string]any {
		return map[string]any{"demo-mcp": map[string]any{"type": "remote", "url": remoteMCP.URL, "enabled": true}}
	})

	entry, cleanup := g.issueWorkflowMCPEntry(rec, "build", "msg_once_1")
	defer cleanup()
	authHdr := entry["headers"].(map[string]string)["Authorization"]

	events, unsub := runnerSvc.Subscribe(rec.ID)
	defer unsub()

	// Approve prompt #1 ("once") for target A, reject prompt #2 for target B!
	var promptCount atomic.Int32
	approverDone := make(chan struct{})
	go func() {
		defer close(approverDone)
		deadline := time.After(6 * time.Second)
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
				n := promptCount.Add(1)
				replyBody := `{"reply":"once"}`
				if n >= 2 {
					replyBody = `{"reply":"reject","message":"different target rejected"}`
				}
				replyReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5498/api/hoxi/permission/"+pid+"/reply", strings.NewReader(replyBody))
				replyReq.Header.Set("Content-Type", "application/json")
				g.mux.ServeHTTP(httptest.NewRecorder(), replyReq)
				if n >= 2 {
					return
				}
			case <-deadline:
				return
			}
		}
	}()

	// Call A twice with identical canonical args (reordered keys -> 1 prompt),
	// then call B with different args -> MUST trigger a 2nd prompt and get denied!
	script := `
r1 = call_tool("demo_update", id=1, target="A")
r2 = call_tool("demo_update", target="A", id=1)
b_denied = False
try:
    call_tool("demo_update", id=2, target="B")
except ToolError as e:
    b_denied = bool(e.denied)
result = {"a1": r1["target"], "a2": r2["target"], "bDenied": b_denied}
`
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      runner.BuiltInWorkflowMCPToolName,
			"arguments": map[string]any{"script": script},
		},
	})
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5498"+workflowMCPPath, strings.NewReader(string(body)))
	req.Host = "127.0.0.1:5498"
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", authHdr)
	w := httptest.NewRecorder()
	g.mux.ServeHTTP(w, req)
	<-approverDone

	var resp struct {
		Result struct {
			IsError           bool           `json:"isError"`
			StructuredContent map[string]any `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v (raw=%s)", err, w.Body.String())
	}
	if resp.Result.IsError {
		t.Fatalf("unexpected workflow error: %+v", resp.Result.StructuredContent)
	}
	resMap, _ := resp.Result.StructuredContent["result"].(map[string]any)
	if resMap["a1"] != "A" || resMap["a2"] != "A" || resMap["bDenied"] != true {
		t.Fatalf("expected target A allowed and target B denied, got %+v", resMap)
	}
	if promptCount.Load() != 2 {
		t.Fatalf("expected 2 prompts (1 for A, 1 for B), got %d", promptCount.Load())
	}
	if callsForA.Load() != 2 || callsForB.Load() != 0 {
		t.Fatalf("expected 2 calls for A and 0 for B, got A=%d B=%d", callsForA.Load(), callsForB.Load())
	}
}
