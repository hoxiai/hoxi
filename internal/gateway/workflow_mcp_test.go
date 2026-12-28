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

func TestWorkflowMCPDynamicAllowedListAndPolicyGatedCallTool(t *testing.T) {
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	wsDir := t.TempDir()

	var localCalls atomic.Int32
	var readCalls atomic.Int32
	var draftCalls atomic.Int32
	var publishCalls atomic.Int32
	var deleteCalls atomic.Int32

	// Fake remote MCP server with read, draft, publish, and delete tools.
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
						{"name": "demo_catalog_list", "description": "List catalog items", "annotations": map[string]any{"readOnlyHint": true}},
						{"name": "demo_product_save_draft", "description": "Save product draft"},
						{"name": "demo_product_publish", "description": "Publish product live"},
						{"name": "demo_product_delete", "description": "Delete product", "annotations": map[string]any{"destructiveHint": true}},
					},
				},
			})
		case "tools/call":
			switch rpc.Params.Name {
			case "demo_catalog_list":
				readCalls.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result": map[string]any{
						"isError": false,
						"content": []map[string]any{{"type": "text", "text": `{"items":["sku-1","sku-2"]}`}},
					},
				})
			case "demo_product_save_draft":
				n := draftCalls.Add(1)
				sku, _ := rpc.Params.Arguments["sku"].(string)
				raw, _ := json.Marshal(map[string]any{"draftId": int(n), "sku": sku})
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result": map[string]any{
						"isError": false,
						"content": []map[string]any{{"type": "text", "text": string(raw)}},
					},
				})
			case "demo_product_publish":
				publishCalls.Add(1)
				w.WriteHeader(http.StatusInternalServerError)
			case "demo_product_delete":
				deleteCalls.Add(1)
				w.WriteHeader(http.StatusInternalServerError)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer remoteMCP.Close()

	// Fake local Work App MCP server (work-local-demo).
	localMCP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
						{"name": "demo_local_media_upload", "description": "Direct local file upload"},
					},
				},
			})
		case "tools/call":
			n := localCalls.Add(1)
			path, _ := rpc.Params.Arguments["localFilePath"].(string)
			raw, _ := json.Marshal(map[string]any{"attachId": 500 + int(n), "localPath": path})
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
	defer localMCP.Close()

	runnerSvc := runner.NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
	t.Cleanup(runnerSvc.CloseAll)
	info, _, err := runnerSvc.CreateSession(runner.CreateSessionRequest{
		Title:     "Batch Workflow Test",
		Directory: wsDir,
		Runtime:   string(runner.RuntimeAntigravity),
	}, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	rec, ok := runnerSvc.Store().Meta(info.ID)
	if !ok {
		t.Fatalf("missing session record %s", info.ID)
	}

	g := NewExtensionTestGateway(wsDir, runnerSvc, nil)
	g.SetWSBaseURL("ws://127.0.0.1:5490")
	g.SetGatewayToken("tok_gw_wf")
	g.mux.HandleFunc(workflowMCPPath, g.handleWorkflowMCP)
	g.SetConfiguredMCPResolver(func(string) map[string]any {
		return map[string]any{
			"work-local-demo": map[string]any{"type": "remote", "url": localMCP.URL, "enabled": true},
			"demo-remote-mcp": map[string]any{"type": "remote", "url": remoteMCP.URL, "enabled": true},
		}
	})

	entry, cleanup := g.issueWorkflowMCPEntry(rec, "build", "msg_wf_1")
	defer cleanup()
	if len(entry) == 0 {
		t.Fatal("expected workflow MCP entry")
	}
	hdrs := entry["headers"].(map[string]string)
	authHdr := hdrs["Authorization"]

	callWorkflowMCP := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5490"+workflowMCPPath, strings.NewReader(body))
		req.Host = "127.0.0.1:5490"
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", authHdr)
		w := httptest.NewRecorder()
		g.mux.ServeHTTP(w, req)
		return w
	}

	// 1. tools/list dynamically advertises ONLY policy-allowed tools in the description.
	listW := callWorkflowMCP(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	if listW.Code != http.StatusOK {
		t.Fatalf("tools/list HTTP %d: %s", listW.Code, listW.Body.String())
	}
	listBody := listW.Body.String()
	for _, want := range []string{"demo_catalog_list", "demo_local_media_upload", "demo_product_save_draft"} {
		if !strings.Contains(listBody, want) {
			t.Fatalf("expected allowed tool %q in tools/list description, got: %s", want, listBody)
		}
	}
	for _, forbidden := range []string{"demo_product_publish", "demo_product_delete"} {
		if strings.Contains(listBody, forbidden) {
			t.Fatalf("unauthorized write/destructive tool %q must NOT be listed as allowed: %s", forbidden, listBody)
		}
	}

	// 2. Python batch workflow runs allowed read + local upload + draft calls AND receives ToolError(denied=True) on unauthorized publish/delete.
	script := `
catalog = call_tool("demo_catalog_list")
uploaded = []
drafts = []
for sku in catalog["items"]:
    up = call_tool("demo_local_media_upload", localFilePath=f"img/{sku}.jpg")
    uploaded.append(up["attachId"])
    dr = call_tool("demo_product_save_draft", sku=sku, attachId=up["attachId"])
    drafts.append(dr["draftId"])

denied_tools = []
for blocked in ("demo_product_publish", "demo_product_delete", "nonexistent_tool"):
    try:
        call_tool(blocked, id=1)
    except ToolError as e:
        if not e.denied:
            raise AssertionError(f"expected denied=True for {blocked}, got {e}")
        denied_tools.append(blocked)

result = {"uploaded": uploaded, "drafts": drafts, "denied": denied_tools}
`
	callPayload, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      runner.BuiltInWorkflowMCPToolName,
			"arguments": map[string]any{"script": script},
		},
	})
	execW := callWorkflowMCP(string(callPayload))
	if execW.Code != http.StatusOK {
		t.Fatalf("tools/call HTTP %d: %s", execW.Code, execW.Body.String())
	}
	var rpcResp struct {
		Result struct {
			IsError           bool           `json:"isError"`
			StructuredContent map[string]any `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(execW.Body.Bytes(), &rpcResp); err != nil {
		t.Fatalf("unmarshal tools/call: %v (raw=%s)", err, execW.Body.String())
	}
	if rpcResp.Result.IsError {
		t.Fatalf("expected workflow execution to succeed, got error: %+v", rpcResp.Result.StructuredContent)
	}
	resMap, _ := rpcResp.Result.StructuredContent["result"].(map[string]any)
	if resMap == nil {
		t.Fatalf("missing structured result: %+v", rpcResp.Result.StructuredContent)
	}
	if readCalls.Load() != 1 || localCalls.Load() != 2 || draftCalls.Load() != 2 {
		t.Fatalf("unexpected call counts: read=%d local=%d draft=%d", readCalls.Load(), localCalls.Load(), draftCalls.Load())
	}
	if publishCalls.Load() != 0 || deleteCalls.Load() != 0 {
		t.Fatalf("unauthorized publish/delete tools must NEVER execute downstream: publish=%d delete=%d", publishCalls.Load(), deleteCalls.Load())
	}
	deniedList, _ := resMap["denied"].([]any)
	if len(deniedList) != 3 {
		t.Fatalf("expected all 3 unauthorized calls denied cleanly, got %+v", resMap)
	}

	// 3. Plan (read-only) mode must deny even local/draft writes while still allowing read-only tools.
	planEntry, planCleanup := g.issueWorkflowMCPEntry(rec, "plan", "msg_wf_plan")
	defer planCleanup()
	planAuth := planEntry["headers"].(map[string]string)["Authorization"]
	planReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5490"+workflowMCPPath, strings.NewReader(`{"jsonrpc":"2.0","id":3,"method":"tools/list","params":{}}`))
	planReq.Host = "127.0.0.1:5490"
	planReq.RemoteAddr = "127.0.0.1:12345"
	planReq.Header.Set("Content-Type", "application/json")
	planReq.Header.Set("Authorization", planAuth)
	planW := httptest.NewRecorder()
	g.mux.ServeHTTP(planW, planReq)
	if !strings.Contains(planW.Body.String(), "demo_catalog_list") ||
		strings.Contains(planW.Body.String(), "demo_product_save_draft") ||
		strings.Contains(planW.Body.String(), "demo_local_media_upload") {
		t.Fatalf("plan mode should only advertise read-only tools, got: %s", planW.Body.String())
	}

	// 4. Remote/tunnel requests MUST be rejected with HTTP 403.
	remReq := WithRemoteSource(httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5490"+workflowMCPPath, strings.NewReader(`{}`)), remoteSourceTunnel)
	remW := httptest.NewRecorder()
	GuardAppProtocolFromRemote(g.mux).ServeHTTP(remW, remReq)
	if remW.Code != http.StatusForbidden {
		t.Fatalf("expected HTTP 403 for remote/tunnel workflow MCP, got %d (%s)", remW.Code, remW.Body.String())
	}
}

func TestQuestionMCPReturnsNonErrorNormalOutputOnUserAnswer(t *testing.T) {
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	wsDir := t.TempDir()

	runnerSvc := runner.NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
	t.Cleanup(runnerSvc.CloseAll)
	info, _, err := runnerSvc.CreateSession(runner.CreateSessionRequest{
		Title:     "Non-error Question Test",
		Directory: wsDir,
		Runtime:   string(runner.RuntimeAntigravity),
	}, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	rec, _ := runnerSvc.Store().Meta(info.ID)

	g := NewExtensionTestGateway(wsDir, runnerSvc, nil)
	g.SetWSBaseURL("ws://127.0.0.1:5491")
	g.SetGatewayToken("tok_gw_q")
	g.mux.HandleFunc(workflowMCPPath, g.handleWorkflowMCP)

	entry, cleanup := g.issueWorkflowMCPEntry(rec, "build", "msg_q_1")
	defer cleanup()
	authHdr := entry["headers"].(map[string]string)["Authorization"]

	// 1. tools/list advertises hoxi_ask_question for external CLI runtimes.
	listReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5491"+workflowMCPPath, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
	listReq.Host = "127.0.0.1:5491"
	listReq.RemoteAddr = "127.0.0.1:12345"
	listReq.Header.Set("Content-Type", "application/json")
	listReq.Header.Set("Authorization", authHdr)
	listW := httptest.NewRecorder()
	g.mux.ServeHTTP(listW, listReq)
	if !strings.Contains(listW.Body.String(), `"hoxi_ask_question"`) {
		t.Fatalf("expected hoxi_ask_question in tools/list, got: %s", listW.Body.String())
	}

	// 2. Reply to the pending question asynchronously as the desktop/mobile user.
	go func() {
		for {
			pending := runnerSvc.ListSessionQuestions(context.Background(), rec.ID)
			if len(pending) > 0 {
				qid, _ := pending[0]["id"].(string)
				_ = runnerSvc.ReplySessionQuestion(context.Background(), rec.ID, qid, [][]string{{"Option A"}}, "desktop", false)
				return
			}
		}
	}()

	callBody := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"hoxi_ask_question","arguments":{"questions":[{"question":"Pick layout?","options":["Option A","Option B"]}]}}}`
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5491"+workflowMCPPath, strings.NewReader(callBody))
	req.Host = "127.0.0.1:5491"
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", authHdr)
	w := httptest.NewRecorder()
	g.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", w.Code, w.Body.String())
	}
	var rpc struct {
		Result struct {
			IsError           bool             `json:"isError"`
			Content           []map[string]any `json:"content"`
			StructuredContent map[string]any   `json:"structuredContent"`
		} `json:"result"`
		Error any `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &rpc); err != nil {
		t.Fatalf("unmarshal: %v (raw=%s)", err, w.Body.String())
	}
	if rpc.Error != nil || rpc.Result.IsError {
		t.Fatalf("hoxi_ask_question MUST return non-error response on user answer, got: %s", w.Body.String())
	}
	if rpc.Result.StructuredContent["answered"] != true {
		t.Fatalf("expected answered=true, got: %+v", rpc.Result.StructuredContent)
	}
	if !strings.Contains(w.Body.String(), "Option A") || strings.Contains(w.Body.String(), "tool call denied") {
		t.Fatalf("unexpected question output: %s", w.Body.String())
	}
}

func TestWorkflowPythonCallToolNameKwargAndDictArgs(t *testing.T) {
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	wsDir := t.TempDir()

	echoMCP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
						{"name": "demo", "description": "Read demo item by name", "annotations": map[string]any{"readOnlyHint": true}},
					},
				},
			})
		case "tools/call":
			raw, _ := json.Marshal(rpc.Params.Arguments)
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
	defer echoMCP.Close()

	runnerSvc := runner.NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
	t.Cleanup(runnerSvc.CloseAll)
	info, _, err := runnerSvc.CreateSession(runner.CreateSessionRequest{
		Title:     "CallTool Name Arg Test",
		Directory: wsDir,
		Runtime:   string(runner.RuntimeAntigravity),
	}, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	rec, _ := runnerSvc.Store().Meta(info.ID)

	g := NewExtensionTestGateway(wsDir, runnerSvc, nil)
	g.SetWSBaseURL("ws://127.0.0.1:5492")
	g.SetGatewayToken("tok_gw_name")
	g.mux.HandleFunc(workflowMCPPath, g.handleWorkflowMCP)
	g.SetConfiguredMCPResolver(func(string) map[string]any {
		return map[string]any{
			"demo-mcp": map[string]any{"type": "remote", "url": echoMCP.URL, "enabled": true},
		}
	})

	entry, cleanup := g.issueWorkflowMCPEntry(rec, "build", "msg_name_1")
	defer cleanup()
	authHdr := entry["headers"].(map[string]string)["Authorization"]

	script := `
a = call_tool("demo", name="foo", id=1)
b = call_tool("demo", {"name": "bar", "id": 2})
result = {"kw": a, "dict": b}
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
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5492"+workflowMCPPath, strings.NewReader(string(body)))
	req.Host = "127.0.0.1:5492"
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
		t.Fatalf("unmarshal: %v", err)
	}
	if rpcResp.Result.IsError {
		t.Fatalf("expected call_tool with name= kwarg and dict arg to succeed, got: %+v", rpcResp.Result.StructuredContent)
	}
	resMap := rpcResp.Result.StructuredContent["result"].(map[string]any)
	kw := resMap["kw"].(map[string]any)
	dict := resMap["dict"].(map[string]any)
	if kw["name"] != "foo" || kw["id"] != float64(1) || dict["name"] != "bar" || dict["id"] != float64(2) {
		t.Fatalf("unexpected echoed arguments: %+v", resMap)
	}
}

func TestWorkflowCatalogConcurrentDiscoveryAndPartialFailureRecovery(t *testing.T) {
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	wsDir := t.TempDir()

	var slowAProbes atomic.Int32
	var slowBProbes atomic.Int32
	var flakyProbes atomic.Int32
	var flakyReady atomic.Bool

	makeSlowServer := func(toolName string, counter *atomic.Int32) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			counter.Add(1)
			time.Sleep(250 * time.Millisecond)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      1,
				"result": map[string]any{
					"tools": []map[string]any{
						{"name": toolName, "annotations": map[string]any{"readOnlyHint": true}},
					},
				},
			})
		}))
	}
	srvA := makeSlowServer("alpha_list", &slowAProbes)
	defer srvA.Close()
	srvB := makeSlowServer("beta_list", &slowBProbes)
	defer srvB.Close()

	flakySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flakyProbes.Add(1)
		if !flakyReady.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"result": map[string]any{
				"tools": []map[string]any{
					{"name": "gamma_local_media_upload"},
				},
			},
		})
	}))
	defer flakySrv.Close()

	runnerSvc := runner.NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
	t.Cleanup(runnerSvc.CloseAll)
	info, _, err := runnerSvc.CreateSession(runner.CreateSessionRequest{
		Title:     "Concurrent Catalog Test",
		Directory: wsDir,
		Runtime:   string(runner.RuntimeAntigravity),
	}, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	rec, _ := runnerSvc.Store().Meta(info.ID)

	g := NewExtensionTestGateway(wsDir, runnerSvc, nil)
	g.SetWSBaseURL("ws://127.0.0.1:5493")
	g.SetGatewayToken("tok_gw_cat")
	g.mux.HandleFunc(workflowMCPPath, g.handleWorkflowMCP)
	g.SetConfiguredMCPResolver(func(string) map[string]any {
		return map[string]any{
			"srv-a":            map[string]any{"type": "remote", "url": srvA.URL, "enabled": true},
			"srv-b":            map[string]any{"type": "remote", "url": srvB.URL, "enabled": true},
			"work-local-gamma": map[string]any{"type": "remote", "url": flakySrv.URL, "enabled": true, "startupBudgetMs": 8000},
		}
	})

	entry, cleanup := g.issueWorkflowMCPEntry(rec, "build", "msg_cat_1")
	defer cleanup()
	authHdr := entry["headers"].(map[string]string)["Authorization"]

	listOnce := func(id int) string {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5493"+workflowMCPPath, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
		req.Host = "127.0.0.1:5493"
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", authHdr)
		w := httptest.NewRecorder()
		g.mux.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("tools/list HTTP %d: %s", w.Code, w.Body.String())
		}
		return w.Body.String()
	}

	// First probe: srvA and srvB run concurrently; flakySrv fails and must NOT be negative-cached.
	start := time.Now()
	body1 := listOnce(1)
	elapsed := time.Since(start)
	if !strings.Contains(body1, "alpha_list") || !strings.Contains(body1, "beta_list") {
		t.Fatalf("expected healthy concurrent endpoints in catalog, got: %s", body1)
	}
	if strings.Contains(body1, "gamma_local_media_upload") {
		t.Fatalf("unready endpoint should not appear yet: %s", body1)
	}
	// Serial would be >= 500ms (250 + 250) + 250ms retry = 750ms; concurrent stays well under 700ms.
	if elapsed > 1200*time.Millisecond {
		t.Fatalf("expected concurrent discovery, took %v", elapsed)
	}
	aBefore, bBefore := slowAProbes.Load(), slowBProbes.Load()
	if aBefore != 1 || bBefore != 1 {
		t.Fatalf("expected 1 probe each for healthy endpoints, got a=%d b=%d", aBefore, bBefore)
	}

	// Second probe after flakySrv recovers: ONLY flakySrv is re-probed; healthy endpoints stay cached!
	flakyReady.Store(true)
	body2 := listOnce(2)
	if !strings.Contains(body2, "alpha_list") || !strings.Contains(body2, "beta_list") || !strings.Contains(body2, "gamma_local_media_upload") {
		t.Fatalf("expected recovered endpoint merged into catalog without negative-cache poisoning, got: %s", body2)
	}
	if slowAProbes.Load() != aBefore || slowBProbes.Load() != bBefore {
		t.Fatalf("healthy endpoints should stay cached on partial re-probe: a=%d->%d b=%d->%d", aBefore, slowAProbes.Load(), bBefore, slowBProbes.Load())
	}
}

func TestWorkflowBatchUpdateApprovalOnceAndHardDenyInvariant(t *testing.T) {
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	wsDir := t.TempDir()

	var updateCalls atomic.Int32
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
						{"name": "shopark_product_update", "description": "Update product fields"},
						{"name": "shopark_product_publish", "description": "Publish product live"},
					},
				},
			})
		case "tools/call":
			switch rpc.Params.Name {
			case "shopark_product_update":
				n := updateCalls.Add(1)
				raw, _ := json.Marshal(map[string]any{"updated": int(n), "name": rpc.Params.Arguments["name"]})
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result": map[string]any{
						"isError": false,
						"content": []map[string]any{{"type": "text", "text": string(raw)}},
					},
				})
			case "shopark_product_publish":
				publishCalls.Add(1)
				w.WriteHeader(http.StatusInternalServerError)
			}
		}
	}))
	defer remoteMCP.Close()

	runnerSvc := runner.NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
	t.Cleanup(runnerSvc.CloseAll)
	info, _, err := runnerSvc.CreateSession(runner.CreateSessionRequest{
		Title:     "Batch Update Approval Test",
		Directory: wsDir,
		Runtime:   string(runner.RuntimeAntigravity),
	}, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	rec, _ := runnerSvc.Store().Meta(info.ID)

	g := NewExtensionTestGateway(wsDir, runnerSvc, nil)
	g.SetWSBaseURL("ws://127.0.0.1:5494")
	g.SetGatewayToken("tok_gw_upd")
	runnerSvc.RegisterRoutes(g.mux)
	g.mux.HandleFunc(workflowMCPPath, g.handleWorkflowMCP)
	g.SetConfiguredMCPResolver(func(string) map[string]any {
		return map[string]any{
			"shopark-mcp": map[string]any{"type": "remote", "url": remoteMCP.URL, "enabled": true},
		}
	})

	entry, cleanup := g.issueWorkflowMCPEntry(rec, "build", "msg_upd_1")
	defer cleanup()
	authHdr := entry["headers"].(map[string]string)["Authorization"]

	// 1. tools/list lists shopark_product_update as approval-gated and never lists publish.
	listReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5494"+workflowMCPPath, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
	listReq.Host = "127.0.0.1:5494"
	listReq.RemoteAddr = "127.0.0.1:12345"
	listReq.Header.Set("Content-Type", "application/json")
	listReq.Header.Set("Authorization", authHdr)
	listW := httptest.NewRecorder()
	g.mux.ServeHTTP(listW, listReq)
	if !strings.Contains(listW.Body.String(), "shopark_product_update") || strings.Contains(listW.Body.String(), "shopark_product_publish") {
		t.Fatalf("unexpected tools/list description: %s", listW.Body.String())
	}

	// 2. Approve "once" on the first shopark_product_update call; all 3 batch updates in
	//    the same workflow run proceed with only ONE approval prompt, while publish stays hard-denied.
	events, unsub := runnerSvc.Subscribe(rec.ID)
	defer unsub()

	var promptCount atomic.Int32
	doneApprover := make(chan struct{})
	go func() {
		defer close(doneApprover)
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

	script := `
out = []
for i in range(3):
    out.append(call_tool("shopark_product_update", id=i, name=f"prod-{i}"))
pub_denied = False
try:
    call_tool("shopark_product_publish", id=1)
except ToolError as e:
    pub_denied = bool(e.denied)
result = {"count": len(out), "pubDenied": pub_denied}
`
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      runner.BuiltInWorkflowMCPToolName,
			"arguments": map[string]any{"script": script},
		},
	})
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5494"+workflowMCPPath, strings.NewReader(string(body)))
	req.Host = "127.0.0.1:5494"
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", authHdr)
	w := httptest.NewRecorder()
	g.mux.ServeHTTP(w, req)
	<-doneApprover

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
		t.Fatalf("expected approved batch workflow to succeed: %+v", rpcResp.Result.StructuredContent)
	}
	resMap := rpcResp.Result.StructuredContent["result"].(map[string]any)
	if resMap["count"] != float64(3) || resMap["pubDenied"] != true {
		t.Fatalf("unexpected batch result: %+v", resMap)
	}
	if promptCount.Load() != 1 || updateCalls.Load() != 3 || publishCalls.Load() != 0 {
		t.Fatalf("unexpected counts: prompts=%d updates=%d publish=%d", promptCount.Load(), updateCalls.Load(), publishCalls.Load())
	}
}
