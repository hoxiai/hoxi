package gateway

import (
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

func TestWorkflowMCPPolicyStatusPreflightAndScopeIsolation(t *testing.T) {
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	wsDir := t.TempDir()

	runnerSvc := runner.NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
	t.Cleanup(runnerSvc.CloseAll)

	info, _, err := runnerSvc.CreateSession(runner.CreateSessionRequest{
		Title:     "Policy Status MCP Test",
		Directory: wsDir,
		Runtime:   string(runner.RuntimeAntigravity),
	}, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	rec, _ := runnerSvc.Store().Meta(info.ID)

	expires := time.Now().Add(2 * time.Hour).UnixMilli()
	lease, err := runnerSvc.SignAutonomyLease(runner.AutonomyLeaseInput{
		AppID:          "1688",
		StoreID:        "store-1688-default",
		AllowedDomains: []string{"*.1688.com"},
		AllowedActions: []string{"browser.click", "browser.upload", "catalog.publish.low_risk"},
		MaxItemsPerRun: 5,
		MaxDailyWrites: 12,
		ExpiresAt:      expires,
		Note:           "TOP_SECRET_SIGNING_KEY_MATERIAL",
	}, "desktop")
	if err != nil {
		t.Fatalf("SignAutonomyLease: %v", err)
	}
	if err := runnerSvc.BindSessionAutonomyScope(info.ID, runner.AutonomySessionScope{
		AppID:   "1688",
		StoreID: "store-1688-default",
		LeaseID: lease.ID,
	}); err != nil {
		t.Fatalf("BindSessionAutonomyScope: %v", err)
	}

	g := NewExtensionTestGateway(wsDir, runnerSvc, nil)
	g.SetWSBaseURL("ws://127.0.0.1:5496")
	g.SetGatewayToken("tok_gw_status")
	g.mux.HandleFunc(workflowMCPPath, g.handleWorkflowMCP)

	entry, cleanup := g.issueWorkflowMCPEntry(rec, "build", "msg_status_1")
	defer cleanup()
	authHdr := entry["headers"].(map[string]string)["Authorization"]

	postMCP := func(body string, extraHeaders map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5496"+workflowMCPPath, strings.NewReader(body))
		req.Host = "127.0.0.1:5496"
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", authHdr)
		for k, v := range extraHeaders {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		g.mux.ServeHTTP(w, req)
		return w
	}

	// 1. tools/list exposes hoxi_policy_status with readOnlyHint=true.
	listW := postMCP(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`, nil)
	if listW.Code != http.StatusOK {
		t.Fatalf("tools/list failed (%d): %s", listW.Code, listW.Body.String())
	}
	if !strings.Contains(listW.Body.String(), `"name":"hoxi_policy_status"`) {
		t.Fatalf("tools/list missing hoxi_policy_status: %s", listW.Body.String())
	}

	// 2. Call hoxi_policy_status without args inherits session-bound (appId, storeId, leaseId).
	callW := postMCP(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"hoxi_policy_status","arguments":{}}}`, nil)
	if callW.Code != http.StatusOK {
		t.Fatalf("tools/call failed (%d): %s", callW.Code, callW.Body.String())
	}
	rawBody := callW.Body.String()
	if strings.Contains(rawBody, "TOP_SECRET_SIGNING_KEY_MATERIAL") {
		t.Fatalf("response leaked lease note/secret: %s", rawBody)
	}
	var rpcResp struct {
		Result struct {
			IsError           bool           `json:"isError"`
			StructuredContent map[string]any `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(callW.Body.Bytes(), &rpcResp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	sc := rpcResp.Result.StructuredContent
	if rpcResp.Result.IsError || sc["hasActiveLease"] != true || sc["leaseId"] != lease.ID ||
		sc["remainingDailyQuota"] != float64(12) || sc["browserAutoSubmitAuthorized"] != true ||
		sc["killSwitchEngaged"] != false {
		t.Fatalf("unexpected hoxi_policy_status response: %+v", rpcResp)
	}

	// 3. Cross-store or cross-app query in a bound session is denied.
	for _, badArgs := range []string{
		`{"appId":"other-app","storeId":"store-1688-default"}`,
		`{"appId":"1688","storeId":"store-other"}`,
	} {
		denyW := postMCP(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"hoxi_policy_status","arguments":`+badArgs+`}}`, nil)
		var denyResp struct {
			Result struct {
				IsError           bool           `json:"isError"`
				StructuredContent map[string]any `json:"structuredContent"`
			} `json:"result"`
		}
		if err := json.Unmarshal(denyW.Body.Bytes(), &denyResp); err != nil {
			t.Fatal(err)
		}
		if !denyResp.Result.IsError || denyResp.Result.StructuredContent["denied"] != true {
			t.Fatalf("expected cross-scope denial for %s, got %+v", badArgs, denyResp)
		}
	}

	// 4. Remote tunnel request is still blocked with 403.
	tunReq := WithRemoteSource(
		httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5496"+workflowMCPPath, strings.NewReader(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"hoxi_policy_status","arguments":{}}}`)),
		remoteSourceTunnel,
	)
	tunReq.Host = "127.0.0.1:5496"
	tunReq.RemoteAddr = "127.0.0.1:12345"
	tunReq.Header.Set("Content-Type", "application/json")
	tunReq.Header.Set("Authorization", authHdr)
	tunW := httptest.NewRecorder()
	g.mux.ServeHTTP(tunW, tunReq)
	if tunW.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on tunnel request, got %d: %s", tunW.Code, tunW.Body.String())
	}
}

func TestWorkflowMCPDescriptionIncludesMountedWorkAppToolsAndInitializeRetry(t *testing.T) {
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	wsDir := t.TempDir()

	// Mock work-local-1688 MCP endpoint that requires initialize before tools/list
	// (returns HTTP 200 with JSON-RPC error when uninitialized, exercising the new retry fix).
	var initSeen atomic.Bool
	workLocal1688 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&rpc); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch rpc.Method {
		case "initialize":
			initSeen.Store(true)
			w.Header().Set("Mcp-Session-Id", "mcp-ses-1688")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc.ID,
				"result":  map[string]any{"protocolVersion": hostMCPVersion},
			})
		case "tools/list":
			if r.Header.Get("Mcp-Session-Id") != "mcp-ses-1688" {
				// HTTP 200 JSON-RPC error simulating stateful Streamable HTTP MCP server.
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"error":   map[string]any{"code": -32000, "message": "session not initialized"},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc.ID,
				"result": map[string]any{
					"tools": []map[string]any{
						{"name": "1688_orders_list", "description": "List 1688 orders", "annotations": map[string]any{"readOnlyHint": true}},
						{"name": "1688_local_media_upload", "description": "Upload local image"},
						{"name": "1688_offer_save_draft", "description": "Save offer draft"},
						{"name": "1688_offer_delete", "description": "Delete offer", "annotations": map[string]any{"destructiveHint": true}},
					},
				},
			})
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer workLocal1688.Close()

	// Mock a second cold-starting/unready work-local-storeapp server (returns 503).
	unreadyLocal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer unreadyLocal.Close()

	runnerSvc := runner.NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
	t.Cleanup(runnerSvc.CloseAll)

	info, _, err := runnerSvc.CreateSession(runner.CreateSessionRequest{
		Title:     "Workflow Desc Sync Test",
		Directory: wsDir,
		Runtime:   string(runner.RuntimeAntigravity),
	}, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	rec, _ := runnerSvc.Store().Meta(info.ID)

	g := NewExtensionTestGateway(wsDir, runnerSvc, nil)
	g.SetWSBaseURL("ws://127.0.0.1:5497")
	g.SetGatewayToken("tok_gw_desc")
	g.mux.HandleFunc(workflowMCPPath, g.handleWorkflowMCP)
	g.SetConfiguredMCPResolver(func(string) map[string]any {
		return map[string]any{
			"work-local-1688":     map[string]any{"type": "remote", "url": workLocal1688.URL, "enabled": true},
			"work-local-storeapp": map[string]any{"type": "remote", "url": unreadyLocal.URL, "enabled": true},
		}
	})

	fetchWorkflowDesc := func(mode string) string {
		t.Helper()
		entry, cleanup := g.issueWorkflowMCPEntry(rec, mode, "msg_desc_"+mode)
		defer cleanup()
		authHdr := entry["headers"].(map[string]string)["Authorization"]
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5497"+workflowMCPPath, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
		req.Host = "127.0.0.1:5497"
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", authHdr)
		w := httptest.NewRecorder()
		g.mux.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("tools/list (%s) failed: %d %s", mode, w.Code, w.Body.String())
		}
		var resp struct {
			Result struct {
				Tools []struct {
					Name        string `json:"name"`
					Description string `json:"description"`
				} `json:"tools"`
			} `json:"result"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		for _, tool := range resp.Result.Tools {
			if tool.Name == runner.BuiltInWorkflowMCPToolName {
				return tool.Description
			}
		}
		t.Fatalf("hoxi_run_workflow not found in tools/list: %s", w.Body.String())
		return ""
	}

	buildDesc := fetchWorkflowDesc("build")
	if !initSeen.Load() {
		t.Fatal("expected initialize handshake retry on JSON-RPC uninitialized error")
	}
	for _, want := range []string{
		"work-local-1688 [1688_*]:",
		"1688_orders_list",
		"1688_local_media_upload",
		"1688_offer_save_draft",
		"work-local-storeapp [storeapp_* non-destructive local tools; discovered on first call_tool]",
	} {
		if !strings.Contains(buildDesc, want) {
			t.Errorf("build description missing %q\nfull description:\n%s", want, buildDesc)
		}
	}
	if strings.Contains(buildDesc, "1688_offer_delete") {
		t.Errorf("hard-denied destructive tool 1688_offer_delete must not appear in description:\n%s", buildDesc)
	}

	// In plan mode, mutating local tools and unready local write hints must be excluded.
	planDesc := fetchWorkflowDesc("plan")
	if !strings.Contains(planDesc, "1688_orders_list") {
		t.Errorf("plan mode should still advertise read-only 1688_orders_list:\n%s", planDesc)
	}
	for _, forbid := range []string{"1688_local_media_upload", "1688_offer_save_draft", "non-destructive local tools"} {
		if strings.Contains(planDesc, forbid) {
			t.Errorf("plan mode description leaked mutating hint %q:\n%s", forbid, planDesc)
		}
	}
}
