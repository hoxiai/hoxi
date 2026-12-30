package gateway

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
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
func (f *fakeWorkAppMCPExtension) SessionMCPServers(session, dir string) map[string]any {
	return map[string]any{
		f.serverName: map[string]any{
			"type":    "remote",
			"url":     f.mcpURL + "?" + url.Values{"sessionID": {session}, "directory": {dir}}.Encode(),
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
	pkgManifest := `{"id":"1688","version":"1.11.0","session":{"browserPolicy":{"allowedHosts":["*.1688.com"]}}}`
	if err := os.WriteFile(filepath.Join(pkgDir, "work-package.json"), []byte(pkgManifest), 0o600); err != nil {
		t.Fatal(err)
	}

	const validReadOnlyJS = `(()=>({offers:[{id:"offer-1",price:12.5}]}))()`

	// Official local Work App MCP server exposing a script builder tool.
	workAppMCP := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
							"name":        "1688_browser_script",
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
			payload["scriptSha256"] = fmt.Sprintf("%x", sha256.Sum256([]byte(payload["expression"].(string))))
			switch mode {
			case "wrong_hash":
				payload["scriptSha256"] = strings.Repeat("0", 64)
			case "missing_hash":
				delete(payload, "scriptSha256")
			case "wrong_app":
				payload["appId"] = "other"
			case "wrong_kind":
				payload["scriptKind"] = "other"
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
	})

	runnerSvc := runner.NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
	t.Cleanup(runnerSvc.CloseAll)
	runnerSvc.SetBrowserDomainResolver(func(string, string) string { return "https://shop88.1688.com/page/offerlist.htm" })

	browserSvc := browser.New()
	t.Cleanup(browserSvc.Close)

	gw := NewExtensionTestGateway(wsDir, runnerSvc, browserSvc)
	gw.SetWSBaseURL("ws://127.0.0.1:5491")
	gw.SetGatewayToken("gw_tok")
	gw.browserAgentToken = "br_tok"
	const appRoute = "/api/hoxi/work/apps/1688/mcp"
	gw.mux.Handle(appRoute, workAppMCP)
	gw.AttachExtension(&fakeWorkAppMCPExtension{serverName: "work-local-1688", mcpURL: gw.LoopbackBaseURL() + appRoute})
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
		for _, forbidden := range []string{"scriptToken", "appId", "scriptKind", "kind", "scriptSha256", "readOnly"} {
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
	// A configured MCP with the same name, a different tool, or a different
	// session may not confer trust, even with an internally consistent digest.
	grant := &workflowMCPGrant{sessionID: info.ID, directory: wsDir}
	for _, variant := range []string{"configured", "other-tool", "other-session", "remote"} {
		ep := gw.workflowSessionEndpoints(info.ID, wsDir)[0]
		name := "1688_browser_script"
		switch variant {
		case "configured":
			ep.fromExtension = false
		case "other-tool":
			name = "1688_get_status"
		case "other-session":
			ep.URL = strings.Replace(ep.URL, info.ID, "ses_other", 1)
		case "remote":
			ep.URL = strings.Replace(ep.URL, gw.LoopbackBaseURL(), "https://example.org", 1)
		}
		payload := map[string]any{"kind": "competitor_list", "readOnly": true, "expression": validReadOnlyJS, "scriptSha256": fmt.Sprintf("%x", sha256.Sum256([]byte(validReadOnlyJS)))}
		got := gw.maybeSignWorkAppReadOnlyScript(grant, workflowToolEntry{Endpoint: ep, Meta: runner.WorkflowToolMetadata{Name: name}}, payload)
		if got.(map[string]any)["scriptToken"] != nil {
			t.Fatalf("unexpected grant for %s", variant)
		}
	}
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
spec = call_tool("1688_browser_script", mode="readonly")
assert spec.get("scriptToken"), f"expected host-issued scriptToken, got {spec}"

# Allowed: exact signed expression + host-issued scriptToken
eval_res = call_tool("hoxi_browser", action="evaluate", text=spec["expression"], scriptToken=spec["scriptToken"])
args_ro = dict(action="evaluate", text=spec["expression"], appId=spec["appId"], kind=spec["kind"], scriptSha256=spec["scriptSha256"], readOnly=True)
assert call_tool("hoxi_browser", args_ro).get("result") == eval_res.get("result")
for change in [dict(kind="other"), dict(appId="other"), dict(scriptSha256="0"*64), dict(readOnly=False), dict(text="document.title")]:
    try:
        call_tool("hoxi_browser", dict(args_ro, **change))
        raise AssertionError("invalid tuple reached browser")
    except ToolError as e:
        assert e.denied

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

for mode in ["write", "mutating", "wrong_hash", "missing_hash", "wrong_app", "wrong_kind"]:
    assert not call_tool("1688_browser_script", mode=mode).get("scriptToken"), mode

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
	if gotCount != 2 {
		t.Fatalf("expected only the token and the signed tuple to reach backend, got %d", gotCount)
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

	t.Run("strict browser schema and workflow redlines", func(t *testing.T) {
		schema := browserMCPToolDefinition()["inputSchema"].(map[string]any)
		props := schema["properties"].(map[string]any)
		if required := schema["required"].([]string); len(required) != 1 || required[0] != "action" {
			t.Fatalf("workflow fields must remain optional: %v", required)
		}
		for _, name := range []string{"scriptToken", "appId", "kind", "scriptKind", "scriptSha256", "readOnly"} {
			prop, _ := props[name].(map[string]any)
			want := "string"
			if name == "readOnly" {
				want = "boolean"
			}
			if prop["type"] != want {
				t.Fatalf("expected %s: %s, got %v", name, want, prop)
			}
		}
		out := runScript(`
spec = call_tool("1688_browser_script", mode="readonly")
assert spec["readOnly"] is True
args = dict(action="evaluate", text=spec["expression"], readOnly=spec["readOnly"],
            appId=spec["appId"], scriptKind=spec["scriptKind"], scriptSha256=spec["scriptSha256"])
result = call_tool("hoxi_browser", args)["result"]
for bad in [dict(args, kind="different"), dict(args, text=args["text"] + "; 1"),
            dict(action="evaluate", text="document.title")]:
    try:
        call_tool("hoxi_browser", bad)
        raise AssertionError("unexpected evaluate success")
    except ToolError as e:
        assert e.denied
`)
		calls, _ := out["toolCalls"].([]any)
		if out["ok"] != true || !strings.Contains(fmt.Sprint(out["result"]), "offer-1") || len(calls) != 5 {
			t.Fatalf("unexpected workflow result: %v", out)
		}
		for _, raw := range calls[2:] {
			call := raw.(map[string]any)
			if call["tool"] != "hoxi_browser" || call["denied"] != true || call["redlineReason"] != "policy_or_exec_redline" {
				t.Fatalf("expected browser policy redline: %v", call)
			}
		}
		evalMu.Lock()
		defer evalMu.Unlock()
		if len(receivedBrowserPayloads) != gotCount+1 || receivedBrowserPayloads[gotCount]["text"] != validReadOnlyJS {
			t.Fatal("only the original read-only expression should reach the browser")
		}
	})
}

type fakeStoreScopedWorkAppMCPExtension struct {
	serverName string
	mcpURL     string
	storeID    string
}

func (f *fakeStoreScopedWorkAppMCPExtension) HasSessionContext(string) bool { return false }
func (f *fakeStoreScopedWorkAppMCPExtension) ForgetSession(string)          {}
func (f *fakeStoreScopedWorkAppMCPExtension) RegisterRoutes(*http.ServeMux) {}
func (f *fakeStoreScopedWorkAppMCPExtension) Close()                        {}
func (f *fakeStoreScopedWorkAppMCPExtension) SessionMCPServers(session, _ string) map[string]any {
	// Real Work App extension MCP URL carries ?sessionID=<id>&storeId=<store> without a directory param.
	return map[string]any{
		f.serverName: map[string]any{
			"type":    "remote",
			"url":     f.mcpURL + "?" + url.Values{"sessionID": {session}, "storeId": {f.storeID}}.Encode(),
			"enabled": true,
		},
	}
}

func TestWorkflowRunVersionedWorkAppOfferDetailScriptTokenE2E(t *testing.T) {
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	wsDir := t.TempDir()

	// Real installed Work App layout: ~/.hoxi/work/packages/1688/current -> versions/1.11.1/work-package.json
	appDir := filepath.Join(hoxiHome, "work", "packages", "1688")
	verDir := filepath.Join(appDir, "versions", "1.11.1")
	if err := os.MkdirAll(verDir, 0o755); err != nil {
		t.Fatal(err)
	}
	pkgManifest := `{"id":"1688","version":"1.11.1","session":{"browserPolicy":{"allowedHosts":["*.1688.com","detail.1688.com"]}}}`
	if err := os.WriteFile(filepath.Join(verDir, "work-package.json"), []byte(pkgManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("versions", "1.11.1"), filepath.Join(appDir, "current")); err != nil {
		t.Fatal(err)
	}

	const offerDetailJS = `(function () { const clean = function (s) { return String(s || "").trim(); }; return { offerId: "88776655", title: clean(document.title) }; })()`
	offerDetailHash := fmt.Sprintf("%x", sha256.Sum256([]byte(offerDetailJS)))

	// Simulate real 1688 MCP server returning structuredContent + content.
	workAppMCP := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
							"name":        "1688_browser_script",
							"description": "Build 1688 read-only browser extractor script",
							"annotations": map[string]any{"readOnlyHint": true},
						},
					},
				},
			})
		case "tools/call":
			kind, _ := rpc.Params.Arguments["kind"].(string)
			payload := map[string]any{
				"ok":            kind != "failed_ro",
				"kind":          kind,
				"browserAction": "evaluate",
				"readOnly":      true,
				"expression":    offerDetailJS,
				"scriptSha256":  offerDetailHash,
			}
			raw, _ := json.Marshal(payload)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc.ID,
				"result": map[string]any{
					"isError":           false,
					"content":           []map[string]any{{"type": "text", "text": string(raw)}},
					"structuredContent": payload,
				},
			})
		}
	})

	runnerSvc := runner.NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
	t.Cleanup(runnerSvc.CloseAll)
	runnerSvc.SetBrowserDomainResolver(func(string, string) string { return "https://detail.1688.com/offer/88776655.html" })

	browserSvc := browser.New()
	t.Cleanup(browserSvc.Close)

	gw := NewExtensionTestGateway(wsDir, runnerSvc, browserSvc)
	gw.SetWSBaseURL("ws://127.0.0.1:5492")
	gw.SetGatewayToken("gw_tok")
	gw.browserAgentToken = "br_tok"
	const appRoute = "/api/hoxi/work/apps/1688/mcp"
	gw.mux.Handle(appRoute, workAppMCP)
	gw.AttachExtension(&fakeStoreScopedWorkAppMCPExtension{
		serverName: "work-local-1688",
		mcpURL:     gw.LoopbackBaseURL() + appRoute,
		storeID:    "store-1688-default",
	})
	gw.mux.HandleFunc(workflowMCPPath, gw.handleWorkflowMCP)

	var evalMu sync.Mutex
	var evalCount int
	gw.mux.HandleFunc("/api/hoxi/browser/action", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		for _, forbidden := range []string{"scriptToken", "appId", "scriptKind", "kind", "scriptSha256", "readOnly"} {
			if _, exists := body[forbidden]; exists {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "unexpected policy field " + forbidden})
				return
			}
		}
		evalMu.Lock()
		evalCount++
		evalMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"url":    "https://detail.1688.com/offer/88776655.html",
			"result": `{"offerId":"88776655","title":"Demo Offer"}`,
		})
	})

	info, _, err := runnerSvc.CreateSession(runner.CreateSessionRequest{
		Title:     "Versioned 1688 offer_detail E2E",
		Directory: wsDir,
		Runtime:   string(runner.RuntimeAntigravity),
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	rec, _ := runnerSvc.Store().Meta(info.ID)
	entry, cleanup := gw.issueWorkflowMCPEntry(rec, "build", "msg_offer_detail_1")
	defer cleanup()
	authHdr := entry["headers"].(map[string]string)["Authorization"]

	py := `
import hashlib

# 1. Failed ok=False response must NOT receive scriptToken.
failed = call_tool("1688_browser_script", kind="failed_ro")
assert not failed.get("scriptToken"), f"ok=false must not mint token: {failed}"

# 2. Official 1688_browser_script(kind="offer_detail") automatically receives host scriptToken.
spec = call_tool("1688_browser_script", kind="offer_detail")
assert spec.get("ok") is True
assert spec.get("readOnly") is True
assert spec.get("scriptToken"), f"expected host-minted scriptToken, got {spec}"
assert spec.get("appId") == "1688"
assert spec.get("scriptKind") == "offer_detail"

# 3a. Execute with scriptToken -> allowed without approval.
r_tok = call_tool("hoxi_browser", action="evaluate", text=spec["expression"], scriptToken=spec["scriptToken"])
# 3b. Execute with (appId, scriptKind, scriptSha256, readOnly=True) tuple -> also allowed via session-issued grant.
r_tuple = call_tool("hoxi_browser", action="evaluate", text=spec["expression"], appId="1688", scriptKind="offer_detail", scriptSha256=spec["scriptSha256"], readOnly=True)

# 4. Tampering 1 byte of expression -> hard denied (policy_or_exec_redline).
for bad in [
    dict(action="evaluate", text=spec["expression"] + " ", scriptToken=spec["scriptToken"]),
    dict(action="evaluate", text=spec["expression"] + " ", appId="1688", scriptKind="offer_detail", scriptSha256=spec["scriptSha256"], readOnly=True),
    dict(action="evaluate", text="1+1"),
    dict(action="evaluate", text="1+1", appId="1688", scriptKind="offer_detail", scriptSha256=hashlib.sha256(b"1+1").hexdigest(), readOnly=True),
]:
    try:
        call_tool("hoxi_browser", bad)
        raise AssertionError(f"expected denial for {bad}")
    except ToolError as e:
        assert e.denied

result = {"tokResult": r_tok.get("result"), "tupleResult": r_tuple.get("result")}
`
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      runner.BuiltInWorkflowMCPToolName,
			"arguments": map[string]any{"script": py},
		},
	})
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5492"+workflowMCPPath, strings.NewReader(string(body)))
	req.Host = "127.0.0.1:5492"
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
	sc := resp.Result.StructuredContent
	if sc["ok"] != true {
		t.Fatalf("expected versioned offer_detail workflow to succeed, got %+v", sc)
	}
	resMap, _ := sc["result"].(map[string]any)
	if !strings.Contains(fmt.Sprint(resMap["tokResult"]), "88776655") ||
		!strings.Contains(fmt.Sprint(resMap["tupleResult"]), "88776655") {
		t.Fatalf("unexpected evaluate results: %+v", resMap)
	}
	calls, _ := sc["toolCalls"].([]any)
	// 2 browser_script calls + 2 allowed evaluate calls + 4 denied evaluate calls = 8 calls.
	if len(calls) != 8 {
		t.Fatalf("expected 8 tool calls, got %d: %+v", len(calls), calls)
	}
	for i, raw := range calls[4:] {
		c, _ := raw.(map[string]any)
		if c["tool"] != "hoxi_browser" || c["denied"] != true || c["redlineReason"] != "policy_or_exec_redline" {
			t.Fatalf("denied call #%d must hit policy_or_exec_redline, got %+v", i, c)
		}
	}
	evalMu.Lock()
	gotEvalCount := evalCount
	evalMu.Unlock()
	if gotEvalCount != 2 {
		t.Fatalf("expected exactly 2 authorized evaluate calls to reach browser backend, got %d", gotEvalCount)
	}
}
