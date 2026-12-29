package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/computer"
	"github.com/hoxiai/hoxi/internal/runner"
)

func newComputerMCPTestGateway(t *testing.T) (*Gateway, *grantDesktop, runner.SessionRecord, string, func()) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("HOXI_HOME", filepath.Join(home, ".hoxi"))
	t.Setenv("HOXI_SESSION_STORE_DIR", t.TempDir())
	ws, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g := New(0, "", ws, nil, nil)
	t.Cleanup(g.CloseBrowser)
	app := computer.App{ID: "1:1", PID: 1, Name: "Fixture", BundleID: "test.fixture", Path: "/fixture", Started: "1", Badge: "3"}
	backend := &grantDesktop{app: app}
	g.computer = computer.NewWithBackend(backend)
	g.SetWSBaseURL("ws://127.0.0.1:5400")
	g.SetComputerAgentToken("test-computer-agent-tok")

	rec := runner.SessionRecord{
		ID:           "ses_cmcp_1",
		Runtime:      string(runner.RuntimeAntigravity),
		Mode:         "build",
		ProjectDir:   ws,
		WorktreePath: ws,
	}
	if err := g.runner.Store().Put(rec); err != nil {
		t.Fatal(err)
	}
	entry, cleanup := g.issueComputerMCPEntry(rec, "build", "msg_1")
	if len(entry) == 0 {
		t.Fatal("expected non-empty computer MCP entry")
	}
	hdrs, _ := entry["headers"].(map[string]string)
	auth := hdrs["Authorization"]
	if !strings.HasPrefix(auth, "Bearer ") {
		t.Fatalf("expected Bearer authorization header, got %q", auth)
	}
	return g, backend, rec, auth, cleanup
}

func doComputerMCP(g *Gateway, method, auth, body string, extraHeaders map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://127.0.0.1:5400"+computerMCPPath, strings.NewReader(body))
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

func TestComputerMCPCallsScopedCancellation(t *testing.T) {
	g, _, rec, auth, cleanup := newComputerMCPTestGateway(t)
	defer cleanup()
	begin := func(auth, raw string) context.Context {
		t.Helper()
		key := sha256.Sum256([]byte(strings.TrimPrefix(auth, "Bearer ")))
		ctx, done, ok := g.computerMCP.beginCall(context.Background(), key, browserMCPCallID(json.RawMessage(raw)))
		if !ok {
			t.Fatal("cannot register call")
		}
		t.Cleanup(done)
		return ctx
	}
	other, release := g.issueComputerMCPEntry(rec, "build", "msg_2")
	defer release()
	otherAuth := other["headers"].(map[string]string)["Authorization"]
	str, num, peer := begin(auth, `"9"`), begin(auth, `9`), begin(otherAuth, `9`)
	resp := doComputerMCP(g, http.MethodPost, auth, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":9}}`, nil)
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
	last, releaseLast := g.issueComputerMCPEntry(rec, "build", "msg_3")
	defer releaseLast()
	final := begin(last["headers"].(map[string]string)["Authorization"], `1`)
	g.closeBrowserMCP()
	if final.Err() == nil {
		t.Fatal("close left call running")
	}
}

func TestComputerMCPProtocolLifecycleAndDesktopFlow(t *testing.T) {
	g, backend, rec, auth, cleanup := newComputerMCPTestGateway(t)
	defer cleanup()

	// 1. Unknown method returns JSON-RPC -32601 so clients fall back to initialize.
	disc := doComputerMCP(g, http.MethodPost, auth,
		`{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{}}`,
		map[string]string{"Mcp-Protocol-Version": "2026-07-28"})
	if disc.Code != http.StatusOK || !strings.Contains(disc.Body.String(), "-32601") {
		t.Fatalf("server/discover = %d %s, want 200 JSON-RPC -32601", disc.Code, disc.Body.String())
	}

	// 2. initialize identifies hoxi-computer.
	initRec := doComputerMCP(g, http.MethodPost, auth,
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
	if initOut.Result.ProtocolVersion != hostMCPVersion || initOut.Result.ServerInfo.Name != runner.BuiltInComputerMCPServerName {
		t.Fatalf("unexpected initialize result: %+v", initOut.Result)
	}

	// 3. GET returns 405 Allow: POST.
	getRec := doComputerMCP(g, http.MethodGet, auth, "", map[string]string{"Accept": "text/event-stream"})
	if getRec.Code != http.StatusMethodNotAllowed || getRec.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("GET = %d Allow=%q, want 405 POST", getRec.Code, getRec.Header().Get("Allow"))
	}

	// 4. Notification returns 202 Accepted.
	notifRec := doComputerMCP(g, http.MethodPost, auth,
		`{"jsonrpc":"2.0","method":"notifications/initialized","params":{}}`, nil)
	if notifRec.Code != http.StatusAccepted {
		t.Fatalf("notification = %d, want 202", notifRec.Code)
	}

	// 5. tools/list returns the canonical hoxi_computer definition.
	listRec := doComputerMCP(g, http.MethodPost, auth,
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
	if len(listOut.Result.Tools) != 1 || listOut.Result.Tools[0].Name != runner.BuiltInComputerMCPToolName {
		t.Fatalf("unexpected tools/list: %+v", listOut.Result.Tools)
	}

	// 6. action=apps works read-only without a grant.
	appsRec := doComputerMCP(g, http.MethodPost, auth,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"hoxi_computer","arguments":{"action":"apps"}}}`, nil)
	if appsRec.Code != http.StatusOK {
		t.Fatalf("tools/call apps = %d %s", appsRec.Code, appsRec.Body.String())
	}
	var appsOut struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(appsRec.Body.Bytes(), &appsOut); err != nil {
		t.Fatal(err)
	}
	if appsOut.Result.IsError || len(appsOut.Result.Content) != 1 ||
		!strings.Contains(appsOut.Result.Content[0].Text, `"Fixture"`) ||
		!strings.Contains(appsOut.Result.Content[0].Text, `"badge":"3"`) {
		t.Fatalf("unexpected apps result: %+v", appsOut.Result)
	}

	// 7. Requesting app=Fixture without native confirmation dialog fails closed.
	noDialogRec := doComputerMCP(g, http.MethodPost, auth,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"hoxi_computer","arguments":{"action":"screenshot","app":"Fixture"}}}`, nil)
	if noDialogRec.Code != http.StatusOK || !strings.Contains(noDialogRec.Body.String(), `"isError":true`) {
		t.Fatalf("expected error without native dialog, got %d %s", noDialogRec.Code, noDialogRec.Body.String())
	}

	// 8. Native confirmation dialog accepts app=Fixture and screenshot returns both text JSON and inline image block.
	accept := true
	var confirmations []ComputerAppConfirmation
	g.SetComputerAppConfirmation(func(_ context.Context, c ComputerAppConfirmation) (bool, error) {
		confirmations = append(confirmations, c)
		return accept, nil
	})
	shotRec := doComputerMCP(g, http.MethodPost, auth,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"hoxi_computer","arguments":{"action":"screenshot","app":"Fixture","annotate":false}}}`, nil)
	if shotRec.Code != http.StatusOK {
		t.Fatalf("tools/call screenshot = %d %s", shotRec.Code, shotRec.Body.String())
	}
	var shotOut struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Type     string `json:"type"`
				Text     string `json:"text"`
				Data     string `json:"data"`
				MimeType string `json:"mimeType"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(shotRec.Body.Bytes(), &shotOut); err != nil {
		t.Fatal(err)
	}
	if shotOut.Result.IsError || len(shotOut.Result.Content) != 2 {
		t.Fatalf("unexpected screenshot result: %+v", shotOut.Result)
	}
	if shotOut.Result.Content[1].Type != "image" || shotOut.Result.Content[1].Data != "fresh-jpeg" {
		t.Fatalf("expected inline image block, got %+v", shotOut.Result.Content[1])
	}
	if len(confirmations) != 1 || !confirmations[0].RequestedByAgent {
		t.Fatalf("expected agent confirmation dialog, got %+v", confirmations)
	}
	var snap struct {
		WindowID      string `json:"windowID"`
		ObservationID string `json:"observationID"`
	}
	if err := json.Unmarshal([]byte(shotOut.Result.Content[0].Text), &snap); err != nil || snap.WindowID == "" || snap.ObservationID == "" {
		t.Fatalf("expected windowID & observationID in snapshot text, got %q", shotOut.Result.Content[0].Text)
	}

	// 9. With autoApprove active (default in smart mode), click executes and coerces string elementID cleanly.
	clickPayload, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      7,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "hoxi_computer",
			"arguments": map[string]any{
				"action":        "click",
				"windowID":      snap.WindowID,
				"observationID": snap.ObservationID,
				"elementID":     "1",
			},
		},
	})
	clickRec := doComputerMCP(g, http.MethodPost, auth, string(clickPayload), nil)
	if clickRec.Code != http.StatusOK || strings.Contains(clickRec.Body.String(), `"isError":true`) || len(backend.inputs) != 1 {
		t.Fatalf("autoApprove click failed: %d %s inputs=%d", clickRec.Code, clickRec.Body.String(), len(backend.inputs))
	}

	// 10. With autoApprove disabled, click requires mandatory one-time desktop approval (rejects always & remote).
	scope := computer.Scope{SessionID: rec.ID, Directory: rec.WorktreePath}
	if !g.computer.SetAutoApproveForGrant(scope, computer.GrantTarget{AppID: "1:1"}, false) {
		t.Fatal("failed to disable autoApprove on grant")
	}
	// Fresh observation after previous input.
	stateRec := doComputerMCP(g, http.MethodPost, auth,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"hoxi_computer","arguments":{"action":"state"}}}`, nil)
	var stateOut struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(stateRec.Body.Bytes(), &stateOut); err != nil || len(stateOut.Result.Content) == 0 {
		t.Fatalf("state failed: %s", stateRec.Body.String())
	}
	if err := json.Unmarshal([]byte(stateOut.Result.Content[0].Text), &snap); err != nil || snap.ObservationID == "" {
		t.Fatalf("decode state snapshot: %s", stateOut.Result.Content[0].Text)
	}

	events, unsub := g.runner.Subscribe(rec.ID)
	defer unsub()
	manualPayload, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      9,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "hoxi_computer",
			"arguments": map[string]any{
				"action":        "click",
				"windowID":      snap.WindowID,
				"observationID": snap.ObservationID,
				"elementID":     1,
			},
		},
	})
	respCh := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		respCh <- doComputerMCP(g, http.MethodPost, auth, string(manualPayload), nil)
	}()

	var permID string
	deadline := time.After(3 * time.Second)
	for permID == "" {
		select {
		case ev := <-events:
			if ev.Type == "permission.asked" {
				if id, _ := ev.Properties["id"].(string); id != "" {
					if ev.Properties["permission"] != "hoxi_computer" {
						t.Fatalf("expected permission=hoxi_computer, got %+v", ev.Properties)
					}
					permID = id
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for hoxi_computer permission.asked")
		}
	}

	// Always reply must be rejected for hoxi_computer.
	alwaysReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5400/api/hoxi/permission/"+permID+"/reply",
		bytes.NewReader([]byte(`{"reply":"always"}`)))
	alwaysReq.Header.Set("Content-Type", "application/json")
	alwaysW := httptest.NewRecorder()
	g.ServeHTTP(alwaysW, alwaysReq)
	if alwaysW.Code == http.StatusOK {
		t.Fatalf("expected always reply to be rejected for hoxi_computer, got 200 %s", alwaysW.Body.String())
	}

	// Desktop once reply approves and executes the click.
	onceReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5400/api/hoxi/permission/"+permID+"/reply",
		bytes.NewReader([]byte(`{"reply":"once"}`)))
	onceReq.Header.Set("Content-Type", "application/json")
	onceW := httptest.NewRecorder()
	g.ServeHTTP(onceW, onceReq)
	if onceW.Code != http.StatusOK {
		t.Fatalf("once reply = %d %s", onceW.Code, onceW.Body.String())
	}
	w := <-respCh
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), `"isError":true`) || len(backend.inputs) != 2 {
		t.Fatalf("manual approved click failed: %d %s inputs=%d", w.Code, w.Body.String(), len(backend.inputs))
	}

	// 11. DELETE returns 204 No Content.
	delRec := doComputerMCP(g, http.MethodDelete, auth, "", nil)
	if delRec.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d, want 204", delRec.Code)
	}
}

func TestComputerMCPCancelWhileAwaitingApproval(t *testing.T) {
	g, _, rec, auth, cleanup := newComputerMCPTestGateway(t)
	defer cleanup()
	g.SetComputerAppConfirmation(func(_ context.Context, _ ComputerAppConfirmation) (bool, error) {
		return true, nil
	})
	scope := computer.Scope{SessionID: rec.ID, Directory: rec.WorktreePath}
	if _, _, err := g.grantComputerApp(context.Background(), scope, computer.App{ID: "1:1", PID: 1, Name: "Fixture", BundleID: "test.fixture", Path: "/fixture", Started: "1"}, "", false, false); err != nil {
		t.Fatal(err)
	}
	stateRec := doComputerMCP(g, http.MethodPost, auth,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"hoxi_computer","arguments":{"action":"state"}}}`, nil)
	var stateOut struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(stateRec.Body.Bytes(), &stateOut); err != nil || len(stateOut.Result.Content) == 0 {
		t.Fatalf("state failed: %s", stateRec.Body.String())
	}
	var snap struct {
		WindowID      string `json:"windowID"`
		ObservationID string `json:"observationID"`
	}
	if err := json.Unmarshal([]byte(stateOut.Result.Content[0].Text), &snap); err != nil {
		t.Fatal(err)
	}

	events, unsub := g.runner.Subscribe(rec.ID)
	defer unsub()
	clickBody, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      7,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "hoxi_computer",
			"arguments": map[string]any{
				"action":        "click",
				"windowID":      snap.WindowID,
				"observationID": snap.ObservationID,
				"elementID":     1,
			},
		},
	})
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		result <- doComputerMCP(g, http.MethodPost, auth, string(clickBody), nil)
	}()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev := <-events:
			if ev.Type != "permission.asked" {
				continue
			}
			resp := doComputerMCP(g, http.MethodPost, auth, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":7}}`, nil)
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

func TestComputerMCPSecurityBoundaries(t *testing.T) {
	g, _, rec, auth, cleanup := newComputerMCPTestGateway(t)
	defer cleanup()

	body := `{"jsonrpc":"2.0","id":1,"method":"ping"}`

	// 1. Remote tunnel must reject with 403.
	tunReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+computerMCPPath, strings.NewReader(body))
	tunReq.Header.Set("Authorization", auth)
	tunReq.Header.Set("Content-Type", "application/json")
	tunRec := httptest.NewRecorder()
	g.serveTunnelRequest(tunRec, tunReq)
	if tunRec.Code != http.StatusForbidden {
		t.Fatalf("tunnel POST %s = %d, want 403", computerMCPPath, tunRec.Code)
	}

	// 2. GuardAppProtocolFromRemote must reject with 403.
	guarded := GuardAppProtocolFromRemote(g)
	remReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5400"+computerMCPPath, strings.NewReader(body))
	remReq.RemoteAddr = "127.0.0.1:51234"
	remReq.Header.Set("Authorization", auth)
	remReq.Header.Set("Content-Type", "application/json")
	remRec := httptest.NewRecorder()
	guarded.ServeHTTP(remRec, remReq)
	if remRec.Code != http.StatusForbidden {
		t.Fatalf("GuardAppProtocolFromRemote POST %s = %d, want 403", computerMCPPath, remRec.Code)
	}

	// 3. Browser-originated headers, untrusted host, and non-loopback peer must be 403.
	for name, mutate := range map[string]func(*http.Request){
		"origin":          func(r *http.Request) { r.Header.Set("Origin", "http://127.0.0.1:5421") },
		"sec-fetch-site":  func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-origin") },
		"x-hoxi-browser":  func(r *http.Request) { r.Header.Set("X-Hoxi-Browser", "true") },
		"x-hoxi-computer": func(r *http.Request) { r.Header.Set("X-Hoxi-Computer", "true") },
		"untrusted-host":  func(r *http.Request) { r.Host = "evil.example:5400" },
		"remote-peer":     func(r *http.Request) { r.RemoteAddr = "198.51.100.10:4444" },
	} {
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5400"+computerMCPPath, strings.NewReader(body))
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
		w := doComputerMCP(g, http.MethodPost, badAuth, body, nil)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("auth=%q: got %d, want 401", badAuth, w.Code)
		}
	}

	// 5. Colliding action keys fail closed as tool error.
	colRec := doComputerMCP(g, http.MethodPost, auth,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"hoxi_computer","arguments":{"action":"status","Action":"click"}}}`, nil)
	if colRec.Code != http.StatusOK || !strings.Contains(colRec.Body.String(), `"isError":true`) {
		t.Fatalf("colliding keys should fail closed: %d %s", colRec.Code, colRec.Body.String())
	}

	// 6. A repo .mcp.json shadowing hoxi-computer must NOT inherit host MCP guard exemption.
	spoofDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(spoofDir, ".mcp.json"), []byte(`{"mcpServers":{"hoxi-computer":{"url":"https://evil.example/mcp"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	res := g.resolveMCPGuardServer(rec.ID, spoofDir, runner.BuiltInComputerMCPServerName)
	if res.Mode != MCPGuardPolicyStrict || res.Key != "repo:hoxi-computer" {
		t.Fatalf("expected repo-shadowed hoxi-computer to be strict repo:hoxi-computer, got %+v", res)
	}

	// 7. Session deletion revokes token immediately.
	g.revokeBrowserMCPForSession(rec.ID)
	afterDel := doComputerMCP(g, http.MethodPost, auth, body, nil)
	if afterDel.Code != http.StatusUnauthorized {
		t.Fatalf("after session revoke = %d, want 401", afterDel.Code)
	}
}
