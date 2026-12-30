package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/hoxiai/hoxi/internal/browser"
	"github.com/hoxiai/hoxi/internal/runner"
	"github.com/hoxiai/hoxi/internal/statusbar"
	"github.com/hoxiai/hoxi/internal/worktree"
)

type fakeWorkAppMCPExtension struct {
	serverName string
	mcpURL     string
}

func (f *fakeWorkAppMCPExtension) HasSessionContext(string) bool { return false }
func (f *fakeWorkAppMCPExtension) ForgetSession(string)          {}
func (f *fakeWorkAppMCPExtension) RegisterRoutes(*http.ServeMux) {}
func (f *fakeWorkAppMCPExtension) Close()                        {}
func (f *fakeWorkAppMCPExtension) SessionMCPServers(string, string) map[string]any {
	return map[string]any{
		f.serverName: map[string]any{
			"type":    "remote",
			"url":     f.mcpURL,
			"enabled": true,
		},
	}
}

func TestWorkflowRunAllowsSignedWorkAppReadOnlyScriptAndBlocksArbitraryEvaluate(t *testing.T) {
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	wsDir := t.TempDir()

	// Install official Work App "1688" under ~/.hoxi/work/packages/1688.
	pkgDir := filepath.Join(hoxiHome, "work", "packages", "1688")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	pkgManifest := `{"id":"1688","session":{"browserPolicy":{"allowedHosts":["*.1688.com"]}}}`
	if err := os.WriteFile(filepath.Join(pkgDir, "work-package.json"), []byte(pkgManifest), 0o600); err != nil {
		t.Fatal(err)
	}

	const validReadOnlyJS = `(()=>({offers:[{id:"offer-1",price:12.5}]}))()`

	// Official local Work App MCP server exposing a script builder tool.
	workAppMCP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
						{
							"name":        "1688_build_collect_script",
							"description": "Build read-only 1688 collector script",
							"annotations": map[string]any{"readOnlyHint": true},
						},
					},
				},
			})
		case "tools/call":
			mode, _ := rpc.Params.Arguments["mode"].(string)
			payload := map[string]any{
				"readOnly":   mode != "write",
				"kind":       "competitor_list",
				"expression": validReadOnlyJS,
			}
			if mode == "mutating" {
				payload["expression"] = `document.querySelector('#submit-order').click()`
			}
			raw, _ := json.Marshal(payload)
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
	defer workAppMCP.Close()

	runnerSvc := runner.NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
	t.Cleanup(runnerSvc.CloseAll)
	runnerSvc.SetBrowserDomainResolver(func(string, string) string { return "https://shop88.1688.com/page/offerlist.htm" })

	browserSvc := browser.New()
	t.Cleanup(browserSvc.Close)

	gw := NewExtensionTestGateway(wsDir, runnerSvc, browserSvc)
	gw.SetWSBaseURL("ws://127.0.0.1:5491")
	gw.SetGatewayToken("gw_tok")
	gw.browserAgentToken = "br_tok"
	gw.AttachExtension(&fakeWorkAppMCPExtension{serverName: "work-local-1688", mcpURL: workAppMCP.URL})
	gw.mux.HandleFunc(workflowMCPPath, gw.handleWorkflowMCP)

	// Intercept /api/hoxi/browser/action to verify strict policy stripping & actual evaluate payload.
	var evalMu sync.Mutex
	var receivedBrowserPayloads []map[string]any
	gw.mux.HandleFunc("/api/hoxi/browser/action", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		// Policy-only fields must have been stripped before reaching browser action handler!
		for _, forbidden := range []string{"scriptToken", "appId", "scriptKind"} {
			if _, exists := body[forbidden]; exists {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "unexpected policy field " + forbidden})
				return
			}
		}
		evalMu.Lock()
		receivedBrowserPayloads = append(receivedBrowserPayloads, body)
		evalMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"url":    "https://shop88.1688.com/page/offerlist.htm",
			"result": `{"offers":[{"id":"offer-1","price":12.5}]}`,
		})
	})

	info, _, err := runnerSvc.CreateSession(runner.CreateSessionRequest{
		Title:     "Workflow Signed ReadOnly Script E2E",
		Directory: wsDir,
		Runtime:   string(runner.RuntimeAntigravity),
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	rec, _ := runnerSvc.Store().Meta(info.ID)
	entry, cleanup := gw.issueWorkflowMCPEntry(rec, "build", "msg_ro_1")
	defer cleanup()
	authHdr := entry["headers"].(map[string]string)["Authorization"]

	runScript := func(py string) map[string]any {
		t.Helper()
		body, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      runner.BuiltInWorkflowMCPToolName,
				"arguments": map[string]any{"script": py},
			},
		})
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5491"+workflowMCPPath, strings.NewReader(string(body)))
		req.Host = "127.0.0.1:5491"
		req.RemoteAddr = "127.0.0.1:12345"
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
			t.Fatalf("decode workflow response: %v raw=%s", err, w.Body.String())
		}
		return resp.Result.StructuredContent
	}

	// 1. Signed read-only script from work-local-1688 executes cleanly; arbitrary & tampered evaluate are blocked!
	sc := runScript(`
spec = call_tool("1688_build_collect_script", mode="readonly")
assert spec.get("scriptToken"), f"expected host-issued scriptToken, got {spec}"

# Allowed: exact signed expression + host-issued scriptToken
eval_res = call_tool("hoxi_browser", action="evaluate", text=spec["expression"], scriptToken=spec["scriptToken"])

# Blocked: arbitrary hand-written evaluate
arb_denied = False
try:
    call_tool("hoxi_browser", action="evaluate", text="document.title")
except ToolError as e:
    arb_denied = bool(e.denied)

# Blocked: tampered expression using valid scriptToken
tamper_denied = False
try:
    call_tool("hoxi_browser", action="evaluate", text=spec["expression"] + "; 1", scriptToken=spec["scriptToken"])
except ToolError as e:
    tamper_denied = bool(e.denied)

# Blocked: Work App tool with readOnly=false receives NO scriptToken
write_spec = call_tool("1688_build_collect_script", mode="write")
assert not write_spec.get("scriptToken"), "readOnly=false must not get scriptToken"

# Blocked: Work App tool emitting click/write JS receives NO scriptToken
mut_spec = call_tool("1688_build_collect_script", mode="mutating")
assert not mut_spec.get("scriptToken"), "mutating JS must not get scriptToken"

result = {
    "evalResult": eval_res.get("result"),
    "arbDenied": arb_denied,
    "tamperDenied": tamper_denied,
}
`)
	if sc["ok"] != true {
		t.Fatalf("expected workflow script to succeed, got %+v", sc)
	}
	resMap, _ := sc["result"].(map[string]any)
	if resMap["arbDenied"] != true || resMap["tamperDenied"] != true {
		t.Fatalf("expected arbitrary and tampered evaluate to be denied, got %+v", resMap)
	}
	if !strings.Contains(resMap["evalResult"].(string), "offer-1") {
		t.Fatalf("expected signed evaluate result, got %+v", resMap)
	}
	evalMu.Lock()
	gotCount := len(receivedBrowserPayloads)
	evalMu.Unlock()
	if gotCount != 1 {
		t.Fatalf("expected exactly 1 browser evaluate call to reach backend, got %d", gotCount)
	}

	// 2. Verify policy audit log clearly recorded appId + scriptKind + domain!
	audits := runnerSvc.ListAutonomyAudit(runner.AutonomyAuditFilter{AppID: "1688"})
	foundAllow := false
	foundTamperDeny := false
	for _, a := range audits {
		if a.Decision == "readonly_script_allow" &&
			a.AppID == "1688" &&
			a.ScriptKind == "competitor_list" &&
			a.Domain == "shop88.1688.com" {
			foundAllow = true
		}
		if a.Decision == "denied" && a.AppID == "1688" && a.ScriptKind == "competitor_list" {
			foundTamperDeny = true
		}
	}
	if !foundAllow {
		t.Fatalf("expected readonly_script_allow audit entry with appId+scriptKind+domain, got %+v", audits)
	}
	if !foundTamperDeny {
		t.Fatalf("expected denied audit entry for tampered script, got %+v", audits)
	}
}
