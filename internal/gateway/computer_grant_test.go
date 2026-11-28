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
	if _, status, err := g.grantComputerApp(ctx, scope, app, "", true); err == nil || status != 503 || g.computer.Current(scope) != nil {
		t.Fatal("agent granted an app without a native dialog", status, err)
	}

	var seen []ComputerAppConfirmation
	accept := false
	g.SetComputerAppConfirmation(func(_ context.Context, c ComputerAppConfirmation) (bool, error) {
		seen = append(seen, c)
		return accept, nil
	})
	if _, status, err := g.grantComputerApp(ctx, scope, app, "", true); err == nil || status != 403 || g.computer.Current(scope) != nil {
		t.Fatal("declined dialog still granted the app", status, err)
	}
	if len(seen) != 1 || !seen[0].RequestedByAgent {
		t.Fatal("agent request not marked in the dialog", seen)
	}

	// The panel's locale is remembered for later agent dialogs.
	accept = true
	if _, status, err := g.grantComputerApp(ctx, scope, app, "zh-CN", false); err != nil || status != 200 {
		t.Fatal("confirmed panel grant failed", status, err)
	}
	g.computer.Revoke(scope)
	if _, _, err := g.grantComputerApp(ctx, scope, app, "", true); err != nil || g.computer.Current(scope) == nil {
		t.Fatal("confirmed agent grant failed", err)
	}
	if last := seen[len(seen)-1]; !last.RequestedByAgent || last.Locale != "zh-CN" {
		t.Fatal("agent dialog lost the remembered locale", last)
	}

	// A second agent dialog cannot stack on top of one still open.
	g.computerConfirming.Store(true)
	if _, status, err := g.grantComputerApp(ctx, scope, app, "", true); err == nil || status != 409 {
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

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
