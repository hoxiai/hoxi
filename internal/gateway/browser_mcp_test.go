package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hoxiai/hoxi-agent/agent"
	"github.com/hoxiai/hoxi/internal/runner"
)

func newBrowserMCPTestGateway(t *testing.T) (*Gateway, runner.SessionRecord, string, func()) {
	t.Helper()
	t.Setenv("HOXI_HOME", t.TempDir())
	t.Setenv("HOXI_SESSION_STORE_DIR", t.TempDir())
	ws := t.TempDir()
	g := New(0, "", ws, nil, nil)
	t.Cleanup(g.CloseBrowser)
	g.SetWSBaseURL("ws://127.0.0.1:5400")
	g.SetBrowserAgentToken("test-browser-agent-tok")

	rec := runner.SessionRecord{
		ID:           "ses_bmcp_1",
		Runtime:      string(runner.RuntimeAntigravity),
		Mode:         "build",
		ProjectDir:   ws,
		WorktreePath: ws,
	}
	if err := g.runner.Store().Put(rec); err != nil {
		t.Fatal(err)
	}
	entry, cleanup := g.issueBrowserMCPEntry(rec, "build", "msg_1")
	if len(entry) == 0 {
		t.Fatal("expected non-empty browser MCP entry")
	}
	hdrs, _ := entry["headers"].(map[string]string)
	auth := hdrs["Authorization"]
	if !strings.HasPrefix(auth, "Bearer ") {
		t.Fatalf("expected Bearer authorization header, got %q", auth)
	}
	return g, rec, auth, cleanup
}

func doBrowserMCP(g *Gateway, method, auth, body string, extraHeaders map[string]string) *httptest.ResponseRecorder {
	var bodyReader *strings.Reader
	if body != "" {
		bodyReader = strings.NewReader(body)
	} else {
		bodyReader = strings.NewReader("")
	}
	req := httptest.NewRequest(method, "http://127.0.0.1:5400"+browserMCPPath, bodyReader)
	req.RemoteAddr = "127.0.0.1:51234"
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, req)
	return rec
}

func TestBrowserMCPCallsScopedCancellation(t *testing.T) {
	g, rec, auth, cleanup := newBrowserMCPTestGateway(t)
	defer cleanup()
	begin := func(auth, raw string) context.Context {
		t.Helper()
		key := sha256.Sum256([]byte(strings.TrimPrefix(auth, "Bearer ")))
		ctx, done, ok := g.browserMCP.beginCall(context.Background(), key, browserMCPCallID(json.RawMessage(raw)))
		if !ok {
			t.Fatal("cannot register call")
		}
		t.Cleanup(done)
		return ctx
	}
	other, release := g.issueBrowserMCPEntry(rec, "build", "msg_2")
	defer release()
	otherAuth := other["headers"].(map[string]string)["Authorization"]
	str, num, peer := begin(auth, `"9"`), begin(auth, `9`), begin(otherAuth, `9`)
	resp := doBrowserMCP(g, http.MethodPost, auth, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":9}}`, nil)
	if resp.Code != http.StatusAccepted || num.Err() == nil || peer.Err() != nil || str.Err() != nil {
		t.Fatalf("incorrect cancellation scope: %d %v %v %v", resp.Code, num.Err(), peer.Err(), str.Err())
	}
	cleanup()
	if str.Err() == nil || peer.Err() != nil {
		t.Fatal("turn cleanup crossed grant boundary")
	}
	g.revokeBrowserMCPForSession(rec.ID)
	if peer.Err() == nil {
		t.Fatal("session revoke left call running")
	}
	last, releaseLast := g.issueBrowserMCPEntry(rec, "build", "msg_3")
	defer releaseLast()
	final := begin(last["headers"].(map[string]string)["Authorization"], `1`)
	g.closeBrowserMCP()
	if final.Err() == nil {
		t.Fatal("close left call running")
	}
}

func TestBrowserMCPCancelWhileAwaitingApproval(t *testing.T) {
	g, rec, auth, cleanup := newBrowserMCPTestGateway(t)
	defer cleanup()
	events, unsub := g.runner.Subscribe(rec.ID)
	defer unsub()
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		result <- doBrowserMCP(g, http.MethodPost, auth,
			`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"hoxi_browser","arguments":{"action":"upload","selector":"@e1","files":["file.txt"]}}}`, nil)
	}()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev := <-events:
			if ev.Type != "permission.asked" {
				continue
			}
			resp := doBrowserMCP(g, http.MethodPost, auth, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":7}}`, nil)
			if resp.Code != http.StatusAccepted {
				t.Fatalf("cancel failed: %d %s", resp.Code, resp.Body.String())
			}
			select {
			case w := <-result:
				if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"isError":true`) {
					t.Fatalf("cancelled call returned %d %s", w.Code, w.Body.String())
				}
				return
			case <-deadline:
				t.Fatal("cancel did not interrupt approval")
			}
		case w := <-result:
			t.Fatalf("call skipped approval: %s", w.Body.String())
		case <-deadline:
			t.Fatal("approval did not start")
		}
	}
}

func TestBrowserMCPProtocolLifecycleAndSnapshot(t *testing.T) {
	g, _, auth, cleanup := newBrowserMCPTestGateway(t)
	defer cleanup()

	// 1. Unknown method (like agy's server/discover with newer protocol version)
	//    returns JSON-RPC -32601 so clients cleanly fall back to initialize.
	disc := doBrowserMCP(g, http.MethodPost, auth,
		`{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{}}`,
		map[string]string{"Mcp-Protocol-Version": "2026-07-28"})
	if disc.Code != http.StatusOK || !strings.Contains(disc.Body.String(), "-32601") {
		t.Fatalf("server/discover = %d %s, want 200 JSON-RPC -32601", disc.Code, disc.Body.String())
	}

	// 2. initialize succeeds and identifies hoxi-browser.
	initRec := doBrowserMCP(g, http.MethodPost, auth,
		`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":"2025-11-25","clientInfo":{"name":"antigravity-client","version":"1.0"}}}`, nil)
	if initRec.Code != http.StatusOK {
		t.Fatalf("initialize = %d %s", initRec.Code, initRec.Body.String())
	}
	var initOut struct {
		Result struct {
			ProtocolVersion string `json:"protocolVersion"`
			ServerInfo      struct {
				Name string `json:"name"`
			} `json:"serverInfo"`
		} `json:"result"`
	}
	if err := json.Unmarshal(initRec.Body.Bytes(), &initOut); err != nil {
		t.Fatal(err)
	}
	if initOut.Result.ProtocolVersion != hostMCPVersion || initOut.Result.ServerInfo.Name != runner.BuiltInBrowserMCPServerName {
		t.Fatalf("unexpected initialize result: %+v", initOut.Result)
	}

	// 3. GET returns 405 Allow: POST (stateless Streamable HTTP).
	getRec := doBrowserMCP(g, http.MethodGet, auth, "", map[string]string{"Accept": "text/event-stream"})
	if getRec.Code != http.StatusMethodNotAllowed || getRec.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("GET = %d Allow=%q, want 405 POST", getRec.Code, getRec.Header().Get("Allow"))
	}

	// 4. Notification returns 202 Accepted.
	notifRec := doBrowserMCP(g, http.MethodPost, auth,
		`{"jsonrpc":"2.0","method":"notifications/initialized","params":{}}`, nil)
	if notifRec.Code != http.StatusAccepted {
		t.Fatalf("notification = %d, want 202", notifRec.Code)
	}

	// 5. tools/list returns the canonical hoxi_browser tool definition.
	listRec := doBrowserMCP(g, http.MethodPost, auth,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list","params":{}}`, nil)
	if listRec.Code != http.StatusOK {
		t.Fatalf("tools/list = %d %s", listRec.Code, listRec.Body.String())
	}
	var listOut struct {
		Result struct {
			Tools []struct {
				Name        string         `json:"name"`
				Description string         `json:"description"`
				InputSchema map[string]any `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listOut); err != nil {
		t.Fatal(err)
	}
	if len(listOut.Result.Tools) != 1 || listOut.Result.Tools[0].Name != runner.BuiltInBrowserMCPToolName {
		t.Fatalf("unexpected tools/list: %+v", listOut.Result.Tools)
	}

	// 6. Read-only snapshot succeeds without approval and returns idle browser state.
	snapRec := doBrowserMCP(g, http.MethodPost, auth,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"hoxi_browser","arguments":{"action":"snapshot"}}}`, nil)
	if snapRec.Code != http.StatusOK {
		t.Fatalf("tools/call snapshot = %d %s", snapRec.Code, snapRec.Body.String())
	}
	var snapOut struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(snapRec.Body.Bytes(), &snapOut); err != nil {
		t.Fatal(err)
	}
	if snapOut.Result.IsError || len(snapOut.Result.Content) != 1 || snapOut.Result.Content[0].Type != "text" || !strings.Contains(snapOut.Result.Content[0].Text, `"tabs":[]`) {
		t.Fatalf("unexpected snapshot tool result: %+v", snapOut.Result)
	}

	// 7. DELETE returns 204 No Content.
	delRec := doBrowserMCP(g, http.MethodDelete, auth, "", nil)
	if delRec.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d, want 204", delRec.Code)
	}

	// 8. Media helper includes image content block alongside text.
	res := browserMCPToolResult(`{"url":"https://example.com"}`, []agent.ContentBlock{{
		Type:     agent.ContentMedia,
		MimeType: "image/jpeg",
		Data:     "ZmFrZS1qcGVn",
	}}, false)
	content, _ := res["content"].([]map[string]any)
	if len(content) != 2 || content[1]["type"] != "image" || content[1]["mimeType"] != "image/jpeg" || content[1]["data"] != "ZmFrZS1qcGVn" {
		t.Fatalf("unexpected media content blocks: %+v", res)
	}
}

func TestBrowserMCPSecurityBoundaries(t *testing.T) {
	g, rec, auth, cleanup := newBrowserMCPTestGateway(t)
	defer cleanup()

	body := `{"jsonrpc":"2.0","id":1,"method":"ping"}`

	// 1. Remote tunnel must reject with 403.
	tunReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+browserMCPPath, strings.NewReader(body))
	tunReq.Header.Set("Authorization", auth)
	tunReq.Header.Set("Content-Type", "application/json")
	tunRec := httptest.NewRecorder()
	g.serveTunnelRequest(tunRec, tunReq)
	if tunRec.Code != http.StatusForbidden {
		t.Fatalf("tunnel POST %s = %d, want 403", browserMCPPath, tunRec.Code)
	}

	// 2. GuardAppProtocolFromRemote (remote dev host) must reject with 403.
	guarded := GuardAppProtocolFromRemote(g)
	remReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5400"+browserMCPPath, strings.NewReader(body))
	remReq.RemoteAddr = "127.0.0.1:51234"
	remReq.Header.Set("Authorization", auth)
	remReq.Header.Set("Content-Type", "application/json")
	remRec := httptest.NewRecorder()
	guarded.ServeHTTP(remRec, remReq)
	if remRec.Code != http.StatusForbidden {
		t.Fatalf("GuardAppProtocolFromRemote POST %s = %d, want 403", browserMCPPath, remRec.Code)
	}

	// 3. Browser-originated headers, untrusted host, non-loopback peer must be 403.
	for name, mutate := range map[string]func(*http.Request){
		"origin": func(r *http.Request) { r.Header.Set("Origin", "http://127.0.0.1:5421") },
		"sec-fetch-site": func(r *http.Request) {
			r.Header.Set("Sec-Fetch-Site", "same-origin")
		},
		"x-hoxi-browser": func(r *http.Request) { r.Header.Set("X-Hoxi-Browser", "true") },
		"untrusted-host": func(r *http.Request) { r.Host = "evil.example:5400" },
		"remote-peer":    func(r *http.Request) { r.RemoteAddr = "198.51.100.10:4444" },
	} {
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5400"+browserMCPPath, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:51234"
		r.Header.Set("Authorization", auth)
		r.Header.Set("Content-Type", "application/json")
		mutate(r)
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s: got %d (%s), want 403", name, w.Code, w.Body.String())
		}
	}

	// 4. Missing or invalid bearer token returns 401.
	for _, badAuth := range []string{"", "Bearer wrong-token", "Basic abc"} {
		w := doBrowserMCP(g, http.MethodPost, badAuth, body, nil)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("auth=%q: got %d, want 401", badAuth, w.Code)
		}
	}

	// 5. Colliding action keys fail closed as tool error.
	colRec := doBrowserMCP(g, http.MethodPost, auth,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"hoxi_browser","arguments":{"action":"snapshot","Action":"upload"}}}`, nil)
	if colRec.Code != http.StatusOK || !strings.Contains(colRec.Body.String(), `"isError":true`) {
		t.Fatalf("colliding keys should fail closed: %d %s", colRec.Code, colRec.Body.String())
	}

	// 6. Session deletion revokes token immediately.
	g.revokeBrowserMCPForSession(rec.ID)
	afterDel := doBrowserMCP(g, http.MethodPost, auth, body, nil)
	if afterDel.Code != http.StatusUnauthorized {
		t.Fatalf("after session revoke = %d, want 401", afterDel.Code)
	}
}

func TestBrowserMCPServerSideApprovalForNonHookRuntime(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	t.Setenv("HOXI_SESSION_STORE_DIR", t.TempDir())
	ws := t.TempDir()
	g := New(0, "", ws, nil, nil)
	t.Cleanup(g.CloseBrowser)
	g.SetWSBaseURL("ws://127.0.0.1:5400")
	g.SetBrowserAgentToken("test-browser-agent-tok")

	rec := runner.SessionRecord{
		ID:           "ses_codex_bmcp",
		Runtime:      string(runner.RuntimeCodex),
		Mode:         "build",
		ProjectDir:   ws,
		WorktreePath: ws,
	}
	if err := g.runner.Store().Put(rec); err != nil {
		t.Fatal(err)
	}
	// Put policy into smart mode so mutating hoxi_browser actions require approval.
	polReq := httptest.NewRequest(http.MethodPut, "http://127.0.0.1:5400/api/hoxi/permission/policy", strings.NewReader(`{"mode":"smart"}`))
	polReq.Header.Set("Content-Type", "application/json")
	polW := httptest.NewRecorder()
	g.ServeHTTP(polW, polReq)
	if polW.Code != http.StatusOK {
		t.Fatalf("set approval policy = %d %s", polW.Code, polW.Body.String())
	}
	entry, cleanup := g.issueBrowserMCPEntry(rec, "build", "msg_codex_1")
	defer cleanup()
	auth := entry["headers"].(map[string]string)["Authorization"]

	events, unsub := g.runner.Subscribe(rec.ID)
	defer unsub()

	respCh := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		respCh <- doBrowserMCP(g, http.MethodPost, auth,
			`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"hoxi_browser","arguments":{"action":"click","selector":"@e1"}}}`, nil)
	}()

	// Wait for permission.asked and reject it.
	var permID string
	deadline := time.After(3 * time.Second)
	for permID == "" {
		select {
		case ev := <-events:
			if ev.Type == "permission.asked" {
				if id, _ := ev.Properties["id"].(string); id != "" {
					meta, _ := ev.Properties["metadata"].(map[string]interface{})
					if meta["tool"] != "hoxi_browser" {
						t.Fatalf("expected metadata.tool=hoxi_browser, got %+v", meta)
					}
					permID = id
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for permission.asked from /api/hoxi/browser/mcp")
		}
	}

	replyBody := bytes.NewReader([]byte(`{"reply":"reject","message":"not now"}`))
	replyReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5400/api/hoxi/permission/"+permID+"/reply", replyBody)
	replyReq.Header.Set("Content-Type", "application/json")
	replyW := httptest.NewRecorder()
	g.ServeHTTP(replyW, replyReq)
	if replyW.Code != http.StatusOK {
		t.Fatalf("permission reply = %d %s", replyW.Code, replyW.Body.String())
	}

	w := <-respCh
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"isError":true`) || !strings.Contains(w.Body.String(), "not now") {
		t.Fatalf("rejected browser MCP call = %d %s", w.Code, w.Body.String())
	}
}

func TestNormalizeBrowserMCPActionArgs(t *testing.T) {
	got, err := normalizeBrowserMCPActionArgs(json.RawMessage(`{"action":"navigate","targetId":"TAB_123","url":"https://example.com"}`))
	if err != nil {
		t.Fatalf("normalize targetId failed: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(got, &m); err != nil {
		t.Fatal(err)
	}
	if m["tabID"] != "TAB_123" {
		t.Fatalf("expected tabID=TAB_123, got %+v", m)
	}
	if _, hasAlias := m["targetId"]; hasAlias {
		t.Fatalf("expected targetId alias removed, got %+v", m)
	}

	// Conflicting tabID + targetId must fail closed.
	if _, err := normalizeBrowserMCPActionArgs(json.RawMessage(`{"action":"tab_select","tabID":"A","targetId":"B"}`)); err == nil {
		t.Fatal("expected conflicting tabID and targetId to be rejected")
	}
	// Non-string alias must fail closed.
	if _, err := normalizeBrowserMCPActionArgs(json.RawMessage(`{"action":"tab_select","targetId":123}`)); err == nil {
		t.Fatal("expected non-string targetId to be rejected")
	}
	// Unknown unrelated keys must remain untouched so downstream DisallowUnknownFields still rejects them.
	keepUnknown, err := normalizeBrowserMCPActionArgs(json.RawMessage(`{"action":"navigate","bogusField":true}`))
	if err != nil || !strings.Contains(string(keepUnknown), `"bogusField"`) {
		t.Fatalf("expected unrelated unknown key preserved for strict validation, got %s err=%v", string(keepUnknown), err)
	}
}
