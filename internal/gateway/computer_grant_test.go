package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hoxiai/hoxi/internal/computer"
	"github.com/hoxiai/hoxi/internal/runner"
)

type grantDesktop struct {
	app            computer.App
	inputs         []computer.Action
	failScreenshot bool
	failKey        bool
}

func (d *grantDesktop) Permissions(context.Context, string) (computer.Permissions, error) {
	return computer.Permissions{Supported: true, Accessibility: true, ScreenRecording: true}, nil
}
func (d *grantDesktop) Apps(context.Context) ([]computer.App, error) {
	return []computer.App{d.app}, nil
}
func (d *grantDesktop) Inspect(_ context.Context, _ computer.App, _ string, image bool) (computer.Snapshot, error) {
	img := ""
	if image {
		if d.failScreenshot {
			return computer.Snapshot{}, errors.New("test_capture_failed")
		}
		img = "fresh-jpeg"
	}
	return computer.Snapshot{
		WindowID: "win-1",
		Windows:  []computer.Window{{ID: "win-1", Title: "Main", Bounds: computer.Rect{X: 10, Y: 10, Width: 500, Height: 400}}},
		Elements: []computer.Element{{ID: 1, Role: "AXTextField", Name: "Search", Bounds: computer.Rect{X: 30, Y: 40, Width: 100, Height: 24}, Focused: len(d.inputs) > 0}},
		Image:    img,
		Width:    500,
		Height:   400,
	}, nil
}
func (d *grantDesktop) Input(_ context.Context, _ computer.App, _ computer.Window, a computer.Action) error {
	d.inputs = append(d.inputs, a)
	if d.failKey && a.Action == "key" {
		return errors.New("test_key_failed")
	}
	return nil
}

// An app is granted only after the native dialog accepts it, for the panel and
// the agent alike; headless mode (no dialog) never grants.
func TestComputerGrantRequiresNativeConfirmation(t *testing.T) {
	app := computer.App{ID: "1:1", PID: 1, Name: "Fixture", BundleID: "test.fixture", Path: "/fixture", Started: "1"}
	scope := computer.Scope{SessionID: "ses_one", Directory: "/repo"}
	ctx := context.Background()

	g := &Gateway{computer: computer.NewWithBackend(&grantDesktop{app: app})}
	if _, status, err := g.grantComputerApp(ctx, scope, app, "", true, false); err == nil || status != 503 || g.computer.Current(scope) != nil {
		t.Fatal("agent granted an app without a native dialog", status, err)
	}

	var seen []ComputerAppConfirmation
	accept := false
	g.SetComputerAppConfirmation(func(_ context.Context, c ComputerAppConfirmation) (bool, error) {
		seen = append(seen, c)
		return accept, nil
	})
	if _, status, err := g.grantComputerApp(ctx, scope, app, "", true, false); err == nil || status != 403 || g.computer.Current(scope) != nil {
		t.Fatal("declined dialog still granted the app", status, err)
	}
	if len(seen) != 1 || !seen[0].RequestedByAgent {
		t.Fatal("agent request not marked in the dialog", seen)
	}

	// The panel's locale is remembered for later agent dialogs.
	accept = true
	if _, status, err := g.grantComputerApp(ctx, scope, app, "zh-CN", false, true); err != nil || status != 200 {
		t.Fatal("confirmed panel grant failed", status, err)
	}
	if cur := g.computer.Current(scope); cur == nil || !cur.AutoApprove || !seen[len(seen)-1].AutoApprove {
		t.Fatalf("expected confirmed grant to disclose and enable AutoApprove, grant=%+v seen=%+v", cur, seen[len(seen)-1])
	}
	g.computer.Revoke(scope)
	if _, _, err := g.grantComputerApp(ctx, scope, app, "", true, false); err != nil || g.computer.Current(scope) == nil {
		t.Fatal("confirmed agent grant failed", err)
	}
	if last := seen[len(seen)-1]; !last.RequestedByAgent || last.Locale != "zh-CN" || last.AutoApprove {
		t.Fatal("agent dialog lost the remembered locale or autoApprove disclosure", last)
	}

	// A second agent dialog cannot stack on top of one still open.
	g.computerConfirming.Store(true)
	if _, status, err := g.grantComputerApp(ctx, scope, app, "", true, false); err == nil || status != 409 {
		t.Fatal("stacked agent dialog allowed", status, err)
	}
}

func TestComputerAutoObserveCompoundTypeAndAutoApproveBoundaries(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("HOXI_HOME", filepath.Join(home, ".hoxi"))
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gw := New(0, "pass", root, nil, nil)
	defer gw.CloseBrowser()
	app := computer.App{ID: "1:1", PID: 1, Name: "Fixture", BundleID: "test.fixture", Path: "/fixture", Started: "1"}
	backend := &grantDesktop{app: app}
	gw.computer = computer.NewWithBackend(backend)
	gw.SetComputerAgentToken("agent-token")
	gw.SetBrowserUIOrigins("http://127.0.0.1:5420")
	gw.SetComputerAppConfirmation(func(_ context.Context, _ ComputerAppConfirmation) (bool, error) {
		return true, nil
	})

	// Create a managed runner session in root
	recCreate := httptest.NewRecorder()
	reqCreate := localRequest(http.MethodPost, "/api/hoxi/sessions", strings.NewReader(`{"runtime":"claude-code","directory":`+string(mustJSON(t, root))+`}`))
	reqCreate.Header.Set("Content-Type", "application/json")
	gw.ServeHTTP(recCreate, reqCreate)
	if recCreate.Code != http.StatusOK {
		t.Fatalf("create session: %d %s", recCreate.Code, recCreate.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(recCreate.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("decode session: %v %s", err, recCreate.Body.String())
	}
	query := "?sessionID=" + created.ID + "&directory=" + root

	// 1. Desktop UI grants app with autoApprove=true
	reqGrant := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5420/api/hoxi/computer/grant"+query, strings.NewReader(`{"appID":"1:1","locale":"zh-CN","autoApprove":true}`))
	reqGrant.Host = "127.0.0.1:5420"
	reqGrant.Header.Set("Origin", "http://127.0.0.1:5420")
	recGrant := httptest.NewRecorder()
	gw.handleComputer(recGrant, reqGrant)
	if recGrant.Code != http.StatusOK || !strings.Contains(recGrant.Body.String(), `"autoApprove":true`) {
		t.Fatalf("grant with autoApprove failed: %d %s", recGrant.Code, recGrant.Body.String())
	}

	// 2. Agent observes initial state
	agentCall := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5420/api/hoxi/computer/action"+query, strings.NewReader(body))
		r.Host = "127.0.0.1:5420"
		r.Header.Set("X-Hoxi-Agent", "true")
		r.Header.Set("Authorization", "Bearer agent-token")
		w := httptest.NewRecorder()
		gw.handleComputer(w, r)
		return w
	}
	recObs := agentCall(`{"action":"state"}`)
	if recObs.Code != http.StatusOK {
		t.Fatalf("initial state failed: %d %s", recObs.Code, recObs.Body.String())
	}
	var snap1 computer.Snapshot
	if err := json.Unmarshal(recObs.Body.Bytes(), &snap1); err != nil || snap1.ObservationID == "" {
		t.Fatalf("decode initial snapshot: %v", err)
	}

	// 3. Agent executes compound type+key with screenshot=true under autoApprove, receiving a fresh observationID + image
	recType := agentCall(`{"action":"type","observationID":"` + snap1.ObservationID + `","windowID":"win-1","elementID":1,"text":"query","key":"Enter","screenshot":true}`)
	if recType.Code != http.StatusOK {
		t.Fatalf("auto-approved compound type+key failed: %d %s", recType.Code, recType.Body.String())
	}
	var postSnap struct {
		computer.InputReceipt
		computer.Snapshot
	}
	if err := json.Unmarshal(recType.Body.Bytes(), &postSnap); err != nil {
		t.Fatalf("decode post-input snapshot: %v", err)
	}
	if postSnap.InputStatus != "dispatched" || postSnap.ObservationStatus != "observed" || postSnap.ObservationID == "" || postSnap.ObservationID == snap1.ObservationID || postSnap.Image != "fresh-jpeg" || len(postSnap.Elements) != 1 {
		t.Fatalf("expected fresh post-input observation with screenshot, got %+v", postSnap)
	}
	if len(backend.inputs) != 3 || backend.inputs[0].Action != "click" || backend.inputs[1].Action != "type" || backend.inputs[2].Action != "key" || backend.inputs[2].Key != "Enter" {
		t.Fatalf("expected click+type+key sequence, got %+v", backend.inputs)
	}

	// 4. Even with autoApprove=true on the grant, switching to ApprovalModeUnattended must reject desktop input
	if _, err := gw.runner.UpdateApprovalPolicy(runner.ApprovalPolicy{Mode: runner.ApprovalModeUnattended}); err != nil {
		t.Fatal(err)
	}
	recUnattended := agentCall(`{"action":"click","observationID":"` + postSnap.ObservationID + `","windowID":"win-1","elementID":1}`)
	if recUnattended.Code != http.StatusForbidden {
		t.Fatalf("unattended mode accepted computer input despite autoApprove: %d %s", recUnattended.Code, recUnattended.Body.String())
	}
	_, _ = gw.runner.UpdateApprovalPolicy(runner.ApprovalPolicy{Mode: runner.ApprovalModeSmart})

	// 5. Pausing resets autoApprove
	reqPause := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5420/api/hoxi/computer/pause"+query, strings.NewReader(`{"paused":true}`))
	reqPause.Host = "127.0.0.1:5420"
	reqPause.Header.Set("Origin", "http://127.0.0.1:5420")
	recPause := httptest.NewRecorder()
	gw.handleComputer(recPause, reqPause)
	if recPause.Code != http.StatusOK || strings.Contains(recPause.Body.String(), `"autoApprove":true`) {
		t.Fatalf("pause did not clear autoApprove: %d %s", recPause.Code, recPause.Body.String())
	}

	// 6. Resume without autoApprove and verify read-only wait works without input approval,
	// while invalid seconds and app-switching on wait are rejected.
	reqResume := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5420/api/hoxi/computer/pause"+query, strings.NewReader(`{"paused":false}`))
	reqResume.Host = "127.0.0.1:5420"
	reqResume.Header.Set("Origin", "http://127.0.0.1:5420")
	gw.handleComputer(httptest.NewRecorder(), reqResume)

	recWait := agentCall(`{"action":"wait","seconds":0.02,"screenshot":true}`)
	if recWait.Code != http.StatusOK {
		t.Fatalf("read-only wait failed without autoApprove: %d %s", recWait.Code, recWait.Body.String())
	}
	var waitSnap computer.WaitResult
	if err := json.Unmarshal(recWait.Body.Bytes(), &waitSnap); err != nil || waitSnap.ObservationID == "" || waitSnap.Image != "fresh-jpeg" || waitSnap.WaitedMs < 1 {
		t.Fatalf("unexpected wait snapshot: %v %+v", err, waitSnap)
	}
	matched := agentCall(`{"action":"wait","windowID":"win-1","seconds":1,"condition":{"kind":"element_present","name":"Search","role":"AXTextField"}}`)
	if matched.Code != http.StatusOK || !strings.Contains(matched.Body.String(), `"conditionStatus":"matched"`) || len(backend.inputs) != 3 {
		t.Fatalf("read-only conditional wait failed: %d %s", matched.Code, matched.Body.String())
	}
	timedOut := agentCall(`{"action":"wait","windowID":"win-1","seconds":0.02,"condition":{"kind":"element_present","name":"No such control"}}`)
	if timedOut.Code != http.StatusOK || !strings.Contains(timedOut.Body.String(), `"conditionStatus":"timed_out"`) || strings.Contains(timedOut.Body.String(), `"observationID"`) {
		t.Fatalf("conditional timeout fabricated a result: %d %s", timedOut.Code, timedOut.Body.String())
	}

	for _, badBody := range []string{
		`{"action":"wait","seconds":0}`,
		`{"action":"wait","seconds":-5}`,
		`{"action":"wait","seconds":61}`,
		`{"action":"wait","clear":true}`,
		`{"action":"wait","condition":{"kind":"window_changed"}}`,
		`{"action":"wait","windowID":"win-1","condition":{"kind":"element_present"}}`,
		`{"action":"wait","windowID":"win-1","condition":{"kind":"window_changed","unknown":true}}`,
		`{"action":"state","windowID":"win-1","condition":{"kind":"window_changed"}}`,
		`{"action":"state","clear":true}`,
		`{"action":"click","seconds":2,"observationID":"` + waitSnap.ObservationID + `","windowID":"win-1","elementID":1}`,
	} {
		recBad := agentCall(badBody)
		if recBad.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for %s, got %d %s", badBody, recBad.Code, recBad.Body.String())
		}
	}
	// wait must never switch apps.
	recBadApp := agentCall(`{"action":"wait","app":"OtherApp","seconds":1}`)
	if recBadApp.Code != http.StatusForbidden && recBadApp.Code != http.StatusConflict {
		t.Fatalf("expected wait with different app rejected, got %d %s", recBadApp.Code, recBadApp.Body.String())
	}

	gw.computer.SetAutoApprove(computer.Scope{SessionID: created.ID, Directory: root}, true)
	backend.failScreenshot = true
	dispatched := agentCall(`{"action":"click","observationID":"` + waitSnap.ObservationID + `","windowID":"win-1","elementID":1,"screenshot":true}`)
	if dispatched.Code != http.StatusOK || !strings.Contains(dispatched.Body.String(), `"inputStatus":"dispatched"`) ||
		!strings.Contains(dispatched.Body.String(), `"observationStatus":"unavailable"`) || !strings.Contains(dispatched.Body.String(), `"observationError":"test_capture_failed"`) ||
		strings.Contains(dispatched.Body.String(), `"completed"`) || strings.Contains(dispatched.Body.String(), `"observationID"`) || len(backend.inputs) != 4 {
		t.Fatalf("dispatch should not claim successful observation: %d %s", dispatched.Code, dispatched.Body.String())
	}
	var retrySnap computer.Snapshot
	observed := agentCall(`{"action":"state"}`)
	if err := json.Unmarshal(observed.Body.Bytes(), &retrySnap); err != nil || retrySnap.ObservationID == "" {
		t.Fatalf("expected fresh read: %d %s", observed.Code, observed.Body.String())
	}
	backend.failKey = true
	partial := agentCall(`{"action":"type","observationID":"` + retrySnap.ObservationID + `","windowID":"win-1","elementID":1,"text":"query","key":"Enter"}`)
	if partial.Code != http.StatusConflict || !strings.Contains(partial.Body.String(), `"inputStatus":"uncertain"`) ||
		!strings.Contains(partial.Body.String(), `observe_before_retry`) || len(backend.inputs) != 7 {
		t.Fatalf("ambiguous compound input should warn against replay: %d %s", partial.Code, partial.Body.String())
	}
}

func TestComputerGrantDefaultAutoApproveByApprovalMode(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("HOXI_HOME", filepath.Join(home, ".hoxi"))
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gw := New(0, "pass", root, nil, nil)
	defer gw.CloseBrowser()
	app := computer.App{ID: "1:1", PID: 1, Name: "Fixture", BundleID: "test.fixture", Path: "/fixture", Started: "1"}
	gw.computer = computer.NewWithBackend(&grantDesktop{app: app})
	gw.SetComputerAgentToken("agent-token")
	gw.SetBrowserUIOrigins("http://127.0.0.1:5420")
	var lastConfirm ComputerAppConfirmation
	gw.SetComputerAppConfirmation(func(_ context.Context, c ComputerAppConfirmation) (bool, error) {
		lastConfirm = c
		return true, nil
	})

	recCreate := httptest.NewRecorder()
	reqCreate := localRequest(http.MethodPost, "/api/hoxi/sessions", strings.NewReader(`{"runtime":"claude-code","directory":`+string(mustJSON(t, root))+`}`))
	reqCreate.Header.Set("Content-Type", "application/json")
	gw.ServeHTTP(recCreate, reqCreate)
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(recCreate.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("create session failed: %d %s", recCreate.Code, recCreate.Body.String())
	}
	query := "?sessionID=" + created.ID + "&directory=" + root
	uiPost := func(op, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5420/api/hoxi/computer/"+op+query, strings.NewReader(body))
		r.Host = "127.0.0.1:5420"
		r.Header.Set("Origin", "http://127.0.0.1:5420")
		w := httptest.NewRecorder()
		gw.handleComputer(w, r)
		return w
	}
	agentPost := func(op, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5420/api/hoxi/computer/"+op+query, strings.NewReader(body))
		r.Host = "127.0.0.1:5420"
		r.Header.Set("X-Hoxi-Agent", "true")
		r.Header.Set("Authorization", "Bearer agent-token")
		w := httptest.NewRecorder()
		gw.handleComputer(w, r)
		return w
	}

	// Outside manual/unattended (auto/smart/trusted), both panel and agent grants default AutoApprove=true.
	for _, mode := range []string{runner.ApprovalModeAuto, runner.ApprovalModeSmart, runner.ApprovalModeTrusted} {
		if _, err := gw.runner.UpdateApprovalPolicy(runner.ApprovalPolicy{Mode: mode}); err != nil {
			t.Fatal(err)
		}
		rec := uiPost("grant", `{"appID":"1:1","locale":"zh-CN"}`)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"autoApprove":true`) || !lastConfirm.AutoApprove {
			t.Fatalf("mode %s panel grant should default AutoApprove=true: code=%d body=%s confirm=%+v", mode, rec.Code, rec.Body.String(), lastConfirm)
		}
		// Explicit opt-out autoApprove=false must still be respected.
		recOptOut := uiPost("grant", `{"appID":"1:1","locale":"zh-CN","autoApprove":false}`)
		if recOptOut.Code != http.StatusOK || strings.Contains(recOptOut.Body.String(), `"autoApprove":true`) || lastConfirm.AutoApprove {
			t.Fatalf("mode %s explicit opt-out failed: code=%d body=%s confirm=%+v", mode, recOptOut.Code, recOptOut.Body.String(), lastConfirm)
		}
		// Agent-initiated grant via state+app also defaults AutoApprove=true.
		uiPost("revoke", `{}`)
		recAgent := agentPost("action", `{"action":"state","app":"Fixture"}`)
		if recAgent.Code != http.StatusOK || !lastConfirm.RequestedByAgent || !lastConfirm.AutoApprove {
			t.Fatalf("mode %s agent grant should default AutoApprove=true: code=%d body=%s confirm=%+v", mode, recAgent.Code, recAgent.Body.String(), lastConfirm)
		}
		if cur := gw.computer.Current(computer.Scope{SessionID: created.ID, Directory: root}); cur == nil || !cur.AutoApprove {
			t.Fatalf("mode %s agent grant did not activate AutoApprove: %+v", mode, cur)
		}
		uiPost("revoke", `{}`)
	}

	// Manual mode keeps AutoApprove=false by default, and /pause enforces exact appID matching.
	if _, err := gw.runner.UpdateApprovalPolicy(runner.ApprovalPolicy{Mode: runner.ApprovalModeManual}); err != nil {
		t.Fatal(err)
	}
	recManual := uiPost("grant", `{"appID":"1:1","locale":"zh-CN"}`)
	if recManual.Code != http.StatusOK || strings.Contains(recManual.Body.String(), `"autoApprove":true`) || lastConfirm.AutoApprove {
		t.Fatalf("manual mode panel grant must keep AutoApprove=false: code=%d body=%s confirm=%+v", recManual.Code, recManual.Body.String(), lastConfirm)
	}
	uiPost("revoke", `{}`)
	recAgentManual := agentPost("action", `{"action":"state","app":"Fixture"}`)
	if recAgentManual.Code != http.StatusOK || lastConfirm.AutoApprove {
		t.Fatalf("manual mode agent grant must keep AutoApprove=false: code=%d confirm=%+v", recAgentManual.Code, lastConfirm)
	}
	if cur := gw.computer.Current(computer.Scope{SessionID: created.ID, Directory: root}); cur == nil || cur.AutoApprove {
		t.Fatalf("manual mode agent grant unexpectedly enabled AutoApprove: %+v", cur)
	}
	// Mismatched appID cannot enable AutoApprove; matching appID enables it; agent token cannot call /pause.
	if mismatch := uiPost("pause", `{"autoApprove":true,"appID":"other:99"}`); mismatch.Code != http.StatusConflict {
		t.Fatalf("expected 409 for mismatched appID, got %d %s", mismatch.Code, mismatch.Body.String())
	}
	if agentPause := agentPost("pause", `{"autoApprove":true,"appID":"1:1"}`); agentPause.Code != http.StatusForbidden {
		t.Fatalf("agent must never enable AutoApprove via /pause: %d %s", agentPause.Code, agentPause.Body.String())
	}
	if match := uiPost("pause", `{"autoApprove":true,"appID":"1:1"}`); match.Code != http.StatusOK || !strings.Contains(match.Body.String(), `"autoApprove":true`) {
		t.Fatalf("expected matching appID to enable AutoApprove: %d %s", match.Code, match.Body.String())
	}

	// Unattended mode refuses AutoApprove on both grant and /pause, and remote tunnel requests are always 403.
	if _, err := gw.runner.UpdateApprovalPolicy(runner.ApprovalPolicy{Mode: runner.ApprovalModeUnattended}); err != nil {
		t.Fatal(err)
	}
	recUnattended := uiPost("grant", `{"appID":"1:1","locale":"zh-CN","autoApprove":true}`)
	if recUnattended.Code != http.StatusOK || strings.Contains(recUnattended.Body.String(), `"autoApprove":true`) || lastConfirm.AutoApprove {
		t.Fatalf("unattended mode must force AutoApprove=false: code=%d body=%s confirm=%+v", recUnattended.Code, recUnattended.Body.String(), lastConfirm)
	}
	if enableUnattended := uiPost("pause", `{"paused":true,"autoApprove":true,"appID":"1:1"}`); enableUnattended.Code != http.StatusForbidden {
		t.Fatalf("unattended mode must reject enabling AutoApprove: %d %s", enableUnattended.Code, enableUnattended.Body.String())
	}
	if cur := gw.computer.Current(computer.Scope{SessionID: created.ID, Directory: root}); cur == nil || cur.Paused || cur.AutoApprove {
		t.Fatalf("rejected unattended /pause must not partially mutate grant state: %+v", cur)
	}
	remoteReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5420/api/hoxi/computer/pause"+query, strings.NewReader(`{"autoApprove":true,"appID":"1:1"}`))
	remoteReq.Host = "127.0.0.1:5420"
	remoteReq.Header.Set("Origin", "http://127.0.0.1:5420")
	remoteReq.Header.Set("X-Hoxi-Remote", "tunnel")
	remoteRec := httptest.NewRecorder()
	gw.handleComputer(remoteRec, remoteReq)
	if remoteRec.Code != http.StatusForbidden {
		t.Fatalf("remote tunnel request must not toggle AutoApprove: %d %s", remoteRec.Code, remoteRec.Body.String())
	}
}

func TestComputerExecutionModeYieldAndActiveRoute(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("HOXI_HOME", filepath.Join(home, ".hoxi"))
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gw := New(0, "pass", root, nil, nil)
	defer gw.CloseBrowser()
	app := computer.App{ID: "1:1", PID: 1, Name: "Fixture", BundleID: "test.fixture", Path: "/fixture", Started: "1"}
	gw.computer = computer.NewWithBackend(&grantDesktop{app: app})
	gw.SetComputerAgentToken("agent-token")
	gw.SetBrowserUIOrigins("http://127.0.0.1:5420")
	confirmCalls := 0
	gw.SetComputerAppConfirmation(func(_ context.Context, _ ComputerAppConfirmation) (bool, error) {
		confirmCalls++
		return true, nil
	})

	recCreate := httptest.NewRecorder()
	reqCreate := localRequest(http.MethodPost, "/api/hoxi/sessions", strings.NewReader(`{"runtime":"claude-code","directory":`+string(mustJSON(t, root))+`}`))
	reqCreate.Header.Set("Content-Type", "application/json")
	gw.ServeHTTP(recCreate, reqCreate)
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(recCreate.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("create session failed: %d %s", recCreate.Code, recCreate.Body.String())
	}
	query := "?sessionID=" + created.ID + "&directory=" + root
	uiReq := func(method, op, body string) *httptest.ResponseRecorder {
		t.Helper()
		path := "http://127.0.0.1:5420/api/hoxi/computer/" + op
		if op != "active" && op != "stop" {
			path += query
		}
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Host = "127.0.0.1:5420"
		r.Header.Set("Origin", "http://127.0.0.1:5420")
		w := httptest.NewRecorder()
		gw.handleComputer(w, r)
		return w
	}

	// Invalid executionMode on grant must fail 400 BEFORE showing native dialog.
	if badGrant := uiReq(http.MethodPost, "grant", `{"appID":"1:1","executionMode":"invalid"}`); badGrant.Code != http.StatusBadRequest || confirmCalls != 0 {
		t.Fatalf("invalid executionMode should fail 400 before dialog: code=%d confirms=%d", badGrant.Code, confirmCalls)
	}

	// Grant with explicit background mode and yieldToUser=false.
	okGrant := uiReq(http.MethodPost, "grant", `{"appID":"1:1","locale":"zh-CN","executionMode":"background","yieldToUser":false}`)
	if okGrant.Code != http.StatusOK || !strings.Contains(okGrant.Body.String(), `"executionMode":"background"`) || !strings.Contains(okGrant.Body.String(), `"yieldToUser":false`) {
		t.Fatalf("grant with executionMode failed: %d %s", okGrant.Code, okGrant.Body.String())
	}

	// GET /api/hoxi/computer/active lists active grants for desktop UI, rejects POST & agent token.
	activeRec := uiReq(http.MethodGet, "active", "")
	if activeRec.Code != http.StatusOK || !strings.Contains(activeRec.Body.String(), `"Fixture"`) || !strings.Contains(activeRec.Body.String(), `"executionMode":"background"`) {
		t.Fatalf("active endpoint did not return grant: %d %s", activeRec.Code, activeRec.Body.String())
	}
	for _, res := range []*httptest.ResponseRecorder{okGrant, activeRec, uiReq(http.MethodGet, "state", "")} {
		if !strings.Contains(res.Body.String(), `"projectName":"`+filepath.Base(root)+`"`) {
			t.Fatalf("desktop grant missing the project: %s", res.Body.String())
		}
	}
	if res := uiReq(http.MethodPost, "pause", `{"appID":"stale","paused":true}`); res.Code != http.StatusConflict || !strings.Contains(uiReq(http.MethodGet, "state", "").Body.String(), `"paused":false`) {
		t.Fatal("stale button changed the replacement grant")
	}
	if badMethod := uiReq(http.MethodPost, "active", `{}`); badMethod.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /active must be 405, got %d", badMethod.Code)
	}
	agentActive := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:5420/api/hoxi/computer/active", nil)
	agentActive.Host = "127.0.0.1:5420"
	agentActive.Header.Set("X-Hoxi-Agent", "true")
	agentActive.Header.Set("Authorization", "Bearer agent-token")
	agentActiveRec := httptest.NewRecorder()
	gw.handleComputer(agentActiveRec, agentActive)
	if agentActiveRec.Code != http.StatusForbidden {
		t.Fatalf("agent must not access /active, got %d", agentActiveRec.Code)
	}

	// Update executionMode and yieldToUser via /pause, and reject invalid mode.
	if badMode := uiReq(http.MethodPost, "pause", `{"executionMode":"nope"}`); badMode.Code != http.StatusBadRequest {
		t.Fatalf("invalid executionMode on /pause must be 400, got %d %s", badMode.Code, badMode.Body.String())
	}
	updated := uiReq(http.MethodPost, "pause", `{"executionMode":"auto","yieldToUser":true}`)
	if updated.Code != http.StatusOK || !strings.Contains(updated.Body.String(), `"executionMode":"auto"`) || !strings.Contains(updated.Body.String(), `"yieldToUser":true`) {
		t.Fatalf("updating executionMode/yieldToUser failed: %d %s", updated.Code, updated.Body.String())
	}
	// The inspector defaults a missing field to true, including after a reload.
	for _, value := range []string{"false", "true"} {
		field := `"yieldToUser":` + value
		for _, res := range []*httptest.ResponseRecorder{
			uiReq(http.MethodPost, "pause", "{"+field+"}"),
			uiReq(http.MethodGet, "state", ""),
		} {
			if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), field) {
				t.Fatalf("expected explicit %s, got %d %s", field, res.Code, res.Body.String())
			}
		}
	}
	for _, body := range []string{`{}`, `{"enabled":false,"extra":1}`, `{"enabled":true}{}`} {
		if res := uiReq(http.MethodPost, "background-only", body); res.Code != 400 {
			t.Fatalf("invalid setting accepted: %s", body)
		}
	}
	if res := uiReq(http.MethodPost, "background-only", `{"enabled":true}`); res.Code != 200 {
		t.Fatal(res.Code, res.Body.String())
	}
	if res := uiReq(http.MethodGet, "permissions", ""); !strings.Contains(res.Body.String(), `"backgroundOnly":true`) {
		t.Fatal(res.Body.String())
	}
	if res := uiReq(http.MethodPost, "pause", `{"executionMode":"auto","autoApprove":true}`); res.Code != 409 {
		t.Fatal("allowed fallback despite global restriction", res.Body.String())
	}
	if res := uiReq(http.MethodPost, "grant", `{"appID":"1:1","executionMode":"foreground"}`); res.Code != 409 {
		t.Fatal("allowed regrant to override background-only", res.Body.String())
	}
	if res := uiReq(http.MethodGet, "active", ""); !strings.Contains(res.Body.String(), `"executionMode":"background"`) {
		t.Fatal("existing grant not restricted", res.Body.String())
	}

	// Gateway validation & security rejection paths for new action parameters.
	agentAction := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5420/api/hoxi/computer/action"+query, strings.NewReader(body))
		r.Host = "127.0.0.1:5420"
		r.Header.Set("X-Hoxi-Agent", "true")
		r.Header.Set("Authorization", "Bearer agent-token")
		rec := httptest.NewRecorder()
		gw.handleComputer(rec, r)
		return rec
	}
	if res := agentAction(`{"action":"status"}`); res.Code != 200 || strings.Contains(res.Body.String(), `"projectName"`) || strings.Contains(res.Body.String(), `"sessionTitle"`) {
		t.Fatalf("agent status must not gain desktop labels: %d %s", res.Code, res.Body.String())
	}
	for _, tc := range []struct {
		name string
		body string
		want int
	}{
		{"region on click", `{"action":"click","region":{"x":0,"y":0,"width":50,"height":50}}`, http.StatusBadRequest},
		{"menuPath on click", `{"action":"click","menuPath":["File","Save"]}`, http.StatusBadRequest},
		{"steps on click", `{"action":"click","steps":[{"action":"key","key":"Tab"}]}`, http.StatusBadRequest},
		{"modifiers on type", `{"action":"type","text":"hi","modifiers":["Meta"]}`, http.StatusBadRequest},
		{"target on wait", `{"action":"wait","target":"gear icon"}`, http.StatusBadRequest},
		{"refine on status", `{"action":"status","refine":true}`, http.StatusBadRequest},
		{"invalid coordinateSpace", `{"action":"click","coordinateSpace":"screen"}`, http.StatusBadRequest},
		{"empty batch steps", `{"action":"batch","windowID":"w1","observationID":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`, http.StatusBadRequest},
	} {
		if res := agentAction(tc.body); res.Code != tc.want {
			t.Fatalf("%s: got %d (%s), want %d", tc.name, res.Code, res.Body.String(), tc.want)
		}
	}
	// BYOK grounding config endpoint: desktop UI only, rejects agent token and empty enabled model.
	if res := uiReq(http.MethodGet, "grounding", ""); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"grounding"`) {
		t.Fatalf("GET /grounding failed: %d %s", res.Code, res.Body.String())
	}
	if res := uiReq(http.MethodPut, "grounding", `{"enabled":true,"providerID":"auto","modelID":"qwen"}`); res.Code != http.StatusBadRequest {
		t.Fatalf("auto grounding provider must be rejected 400, got %d %s", res.Code, res.Body.String())
	}
	if res := uiReq(http.MethodPut, "grounding", `{"enabled":true,"providerID":"dashscope","modelID":"qwen2.5-vl-72b","refine":true}`); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"qwen2.5-vl-72b"`) {
		t.Fatalf("PUT /grounding failed: %d %s", res.Code, res.Body.String())
	}
	if res := uiReq(http.MethodGet, "permissions", ""); !strings.Contains(res.Body.String(), `"groundingEnabled":true`) || !strings.Contains(res.Body.String(), `"groundingModelID":"qwen2.5-vl-72b"`) {
		t.Fatalf("permissions missing grounding disclosure: %s", res.Body.String())
	}
	agentGround := httptest.NewRequest(http.MethodPut, "http://127.0.0.1:5420/api/hoxi/computer/grounding", strings.NewReader(`{"enabled":false}`))
	agentGround.Host = "127.0.0.1:5420"
	agentGround.Header.Set("X-Hoxi-Agent", "true")
	agentGround.Header.Set("Authorization", "Bearer agent-token")
	agentGroundRec := httptest.NewRecorder()
	gw.handleComputer(agentGroundRec, agentGround)
	if agentGroundRec.Code != http.StatusForbidden {
		t.Fatalf("agent must not modify /grounding, got %d", agentGroundRec.Code)
	}
	// Non-agent UI caller must never execute mutating menu or batch actions.
	if res := uiReq(http.MethodPost, "action", `{"action":"menu","menuPath":["File","Save"]}`); res.Code != http.StatusForbidden {
		t.Fatalf("UI caller allowed mutating menu action: %d %s", res.Code, res.Body.String())
	}
	if res := uiReq(http.MethodPost, "action", `{"action":"batch","windowID":"w1","observationID":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","steps":[{"action":"key","key":"Tab"}]}`); res.Code != http.StatusForbidden {
		t.Fatalf("UI caller allowed batch action: %d %s", res.Code, res.Body.String())
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
