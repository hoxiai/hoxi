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
