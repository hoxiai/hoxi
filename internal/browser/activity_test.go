package browser

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/target"
	"github.com/gorilla/websocket"
)

func onlyActivity(t *testing.T, s *Service) Activity {
	t.Helper()
	list := s.ControlActivities()
	if len(list) != 1 {
		t.Fatalf("expected a single controlled browser, got %+v", list)
	}
	return list[0]
}

func TestActivityHandoffInterruptsWaitAndRejectsOldHandles(t *testing.T) {
	t.Setenv("HOXI_BROWSER_HEADLESS", "")
	s := New()
	defer s.Close()
	s.SetDefaultWindowMode(true)
	s.SetAgentToken("secret")
	dir := t.TempDir()
	sc := fakeRunning(t, s, canonicalKey(t, dir, "ses_a"))
	other := fakeRunning(t, s, canonicalKey(t, dir, "ses_b"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	withGate(sc, func(sc *scope) {
		sc.tabID = "tab-1"
		finish := sc.beginActivity("ses_a", dir, Action{Action: "navigate", URL: "https://user:pass@example.org/private?secret=1"}, cancel)
		defer finish()
		view := onlyActivity(t, s)
		if !view.Running || view.Host != "example.org" || view.TabID != "tab-1" || view.SessionID != "ses_a" {
			t.Errorf("bad target %+v", view)
		}
		go func() {
			defer close(done)
			if !s.ControlFromDesktop(view.Handle, "take") {
				t.Error("takeover rejected")
			}
		}()
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
			t.Error("takeover waited for the scope lock before interrupting the request")
		}
		if !sc.controlPending() || sc.baseState().ManualReason != "control_pending" || s.ControlFromDesktop(view.Handle, "resume") {
			t.Error("pending takeover must block racing commands")
		}
	})
	<-done
	manual := onlyActivity(t, s)
	if !sc.manual || !manual.Manual || other.manual || manual.Running || manual.Pending {
		t.Fatalf("unexpected manual control: %+v", manual)
	}
	if w := request(t, s, dir, "ses_a", "action", `{"action":"snapshot"}`, true); w.Code != 403 {
		t.Fatalf("takeover did not block observations: %d", w.Code)
	}
	if s.ControlFromDesktop("ses_a", "resume") || s.ControlFromDesktop(manual.Handle, "unknown") || !s.ControlFromDesktop(manual.Handle, "resume") || sc.manual {
		t.Fatal("manual control could be bypassed or not returned")
	}
	old := onlyActivity(t, s).Handle
	withGate(sc, func(sc *scope) {
		sc.setTabID("tab-2")
		finish := sc.beginActivity("ses_other", dir, Action{Action: "click"}, cancel)
		sc.updateActivityTarget("tab-2", "")
		finish()
	})
	if s.ControlFromDesktop(old, "stop") || s.ControlFromDesktop(manual.Handle, "stop") {
		t.Fatal("stale action affected another owner")
	}
	if !s.ControlFromDesktop(onlyActivity(t, s).Handle, "stop") || !sc.manual || other.manual || len(s.ControlActivities()) != 0 {
		t.Fatal("stop must leave only this browser locked and dismiss the HUD")
	}
	if diag := decodeState(t, request(t, s, dir, "ses_a", "action", `{"action":"diagnostics"}`, true)); diag["manual"] != true || diag["manualReason"] != "user_stop" {
		t.Fatalf("HUD dismissal lost the stop reason: %v", diag)
	}
}

func TestBrowserActivityCleanupAndPassiveModes(t *testing.T) {
	s := New()
	defer s.Close()
	sc := fakeRunning(t, s, canonicalKey(t, t.TempDir(), "ses_shared"))
	withGate(sc, func(sc *scope) {
		for _, bg := range []bool{false, true} {
			sc.setMode(false, bg)
			sc.beginActivity("ses_a", "/work", Action{Action: "click"}, func() {})()
			if len(s.ControlActivities()) != 0 {
				t.Error("headless activity opened a desktop control")
			}
		}
		sc.setMode(true, false)
		sc.tabID = "first"
		finish := sc.beginActivity("ses_a", "/work", Action{Action: "click"}, func() {})
		sc.updateActivityTarget("first", "")
		finish()
	})
	view := onlyActivity(t, s)
	s.ForgetSession("ses_a")
	if len(s.ControlActivities()) != 0 || s.ControlFromDesktop(view.Handle, "take") {
		t.Fatal("shared browser retained a deleted caller")
	}
	withGate(sc, func(sc *scope) {
		sc.extension = &extensionBridge{done: make(chan struct{})}
		finish := sc.beginActivity("ses_link", "/work", Action{Action: "click"}, func() {})
		sc.updateActivityTarget("42", "")
		finish()
	})
	link := onlyActivity(t, s)
	sc.observeLinkActivity(&extensionBridge{done: make(chan struct{})}, extensionReply{DetachedTab: "42"})
	if onlyActivity(t, s).Handle != link.Handle {
		t.Fatal("late detach from an earlier bridge cleared the new indicator")
	}
	sc.extension.close()
	if len(s.ControlActivities()) != 0 || s.ControlFromDesktop(link.Handle, "take") {
		t.Fatal("detached Chrome Link left live controls")
	}
}

func TestActivityPopupOwnershipSurvivesCallerDeletion(t *testing.T) {
	s := New()
	defer s.Close()
	sc := fakeRunning(t, s, canonicalKey(t, t.TempDir(), "workstore_default"))
	sc.bindCallerTab("ses_a", "parent")
	popup := func(id target.ID) {
		sc.handleBrowserTargetEvent(&target.EventTargetCreated{TargetInfo: &target.Info{Type: "page", OpenerID: "parent", TargetID: id}})
	}
	popup("before")
	if sc.agentTabAllowed("before", "ses_b") || !sc.agentTabAllowed("before", "ses_a") {
		t.Fatal("popup did not inherit its caller")
	}
	s.ForgetSession("ses_a")
	popup("after")
	for _, id := range []string{"before", "after", "parent"} {
		if sc.agentTabAllowed(id, "ses_b") {
			t.Fatal("deleted caller's tab was reassigned")
		}
		sc.handleBrowserTargetEvent(&target.EventTargetDestroyed{TargetID: target.ID(id)})
	}
	if !sc.canCloseForAgent("ses_b") {
		t.Fatal("closed targets retained stale ownership")
	}
}

func TestActivityLinkPendingTakeCanBeStopped(t *testing.T) {
	s := New()
	defer s.Close()
	s.SetAgentToken("secret")
	server := httptest.NewServer(http.HandlerFunc(s.ServeExtension))
	defer server.Close()
	s.SetBridgeURL(server.URL)
	dir := t.TempDir()
	decodeState(t, request(t, s, dir, "ses_link", "action", `{"action":"pair"}`, false))
	sc := liveScope(s, canonicalKey(t, dir, "ses_link"))
	var token string
	withGate(sc, func(sc *scope) { token = sc.pairToken })
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), http.Header{"Origin": {"chrome-extension://" + strings.Repeat("a", 32)}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if err := conn.WriteJSON(map[string]string{"token": token}); err != nil {
		t.Fatal(err)
	}
	var msg map[string]any
	if err := conn.ReadJSON(&msg); err != nil || msg["connected"] != true {
		t.Fatalf("link failed: %v", err)
	}
	result := make(chan int, 1)
	go func() {
		result <- request(t, s, dir, "ses_link", "action", `{"action":"wait","timeoutMs":10000}`, true).Code
	}()
	if err := conn.ReadJSON(&msg); err != nil || msg["agentActivity"] != true {
		t.Fatalf("missing badge request: %v", err)
	}
	if err := conn.WriteJSON(extensionReply{Heartbeat: true, ActiveTab: "42"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for onlyActivity(t, s).TabID != "42" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	view := onlyActivity(t, s)
	if view.TabID != "42" || !view.Running {
		t.Fatalf("badge event consumed as action reply: %+v", view)
	}
	done := make(chan bool, 1)
	go func() { done <- s.ControlFromDesktop(view.Handle, "take") }()
	for !sc.controlPending() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !sc.controlPending() || s.ControlFromDesktop(view.Handle, "resume") || !s.ControlFromDesktop(view.Handle, "stop") {
		t.Fatal("pending takeover did not allow escalation to stop")
	}
	select {
	case committed := <-done:
		if !committed || <-result == 200 || !sc.manual || !sc.extension.isDisconnected() || len(s.ControlActivities()) != 0 {
			t.Fatal("stop did not abort the pending command and lock automation")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stop waited for the unanswered Link command")
	}
}

func TestActivitySharedOwnershipAndQueuedDeletion(t *testing.T) {
	t.Setenv("HOXI_BROWSER_HEADLESS", "")
	s := New()
	defer s.Close()
	s.SetAgentToken("secret")
	s.SetDefaultWindowMode(true)
	s.SetProfileResolver(func(_, _ string) string { return "shared" })
	dirA, dirB := t.TempDir(), t.TempDir()
	const take = `{"action":"control","manual":true}`
	const resume = `{"action":"control","manual":false}`
	decodeState(t, request(t, s, dirA, "ses_a", "action", take, false))
	sc := liveScope(s, canonicalKey(t, dirA, "workstore_shared"))
	for _, other := range []scopeKey{{dirB, "ses_b"}, {dirB, "ses_a"}, {dirA, "ses_b"}} {
		if w := request(t, s, other.directory, other.session, "action", resume, false); w.Code != 409 {
			t.Fatalf("another inspector could return control: %d", w.Code)
		}
	}
	if w := request(t, s, dirB, "ses_b", "action", `{"action":"snapshot"}`, true); w.Code != 403 {
		t.Fatal("manual lock must block all automation in the shared browser")
	}
	decodeState(t, request(t, s, dirA, "ses_a", "action", resume, false))
	// Hold the gate like an unrelated conversation and remove only the caller
	// queued behind it. No work should run after the delete returns.
	sc.gate <- struct{}{}
	defer func() { <-sc.gate }()
	result := make(chan int, 1)
	go func() { result <- request(t, s, dirB, "ses_b", "action", `{"action":"snapshot"}`, true).Code }()
	for deadline := time.Now().Add(2 * time.Second); ; {
		s.mu.Lock()
		queued := len(s.activeCallers) == 1
		s.mu.Unlock()
		if queued {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("request never queued")
		}
		time.Sleep(time.Millisecond)
	}
	done := make(chan struct{})
	go func() { s.ForgetSession("ses_b"); close(done) }()
	select {
	case <-done:
		if <-result == 200 || sc.ctx.Err() != nil || len(s.activeCallers) != 0 {
			t.Fatal("deletion executed a queued action, retained a caller, or closed the shared window")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("deletion blocked behind another session")
	}
}

func TestChromeDesktopActivityTargetAndTakeover(t *testing.T) {
	if os.Getenv("HOXI_BROWSER_TEST") != "1" {
		t.Skip("set HOXI_BROWSER_TEST=1 for desktop integration")
	}
	t.Setenv("HOXI_BROWSER_HEADLESS", "")
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<!doctype html><title>Activity</title><button id='ok'>ok</button>"))
	}))
	defer page.Close()
	s := New()
	defer s.Close()
	s.SetAgentToken("secret")
	s.SetProfileRoot(filepath.Join(t.TempDir(), "profile"))
	s.SetDefaultWindowMode(true)
	dir := t.TempDir()
	call := func(body string, agent bool) *httptest.ResponseRecorder {
		return request(t, s, dir, "ses_activity", "action", body, agent)
	}
	first := decodeState(t, call(`{"action":"navigate","url":"`+page.URL+`"}`, true))
	view := onlyActivity(t, s)
	if view.Host != "127.0.0.1" || view.TabID != first["tabID"] || view.Running {
		t.Fatalf("wrong active target: %+v", view)
	}
	sc := liveScope(s, canonicalKey(t, dir, "ses_activity"))
	withGate(sc, func(sc *scope) {
		if sc.outline.tab == nil || sc.outline.tab != sc.tabs[view.TabID] {
			t.Error("no DevTools outline on the controlled tab")
		}
	})
	decodeState(t, call(`{"action":"screenshot"}`, false))
	withGate(sc, func(sc *scope) {
		if sc.outline.tab != nil {
			t.Error("user capture retained the outline")
		}
	})
	second := decodeState(t, call(`{"action":"tab_new","url":"`+page.URL+`/other"}`, true))
	if v := onlyActivity(t, s); v.TabID == view.TabID || v.TabID != second["tabID"] || s.ControlFromDesktop(view.Handle, "take") {
		t.Fatal("tab switch did not invalidate previous control")
	}
	wait := make(chan int, 1)
	go func() { wait <- call(`{"action":"wait","selector":"#missing","timeoutMs":10000}`, true).Code }()
	deadline := time.Now().Add(3 * time.Second)
	for !onlyActivity(t, s).Running && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !s.ControlFromDesktop(onlyActivity(t, s).Handle, "take") || <-wait == 200 || time.Now().After(deadline) {
		t.Fatal("takeover failed to interrupt the live browser wait")
	}
	if call(`{"action":"click","selector":"#ok"}`, true).Code != 403 {
		t.Fatal("AI was able to click after manual takeover")
	}
	decodeState(t, call(`{"action":"control","manual":false}`, false))
	decodeState(t, call(`{"action":"click","selector":"#ok"}`, true))
	if call(`{"action":"tab_select","tabID":"missing"}`, true).Code == 200 || len(s.ControlActivities()) != 0 {
		t.Fatal("failed tab selection advertised the previous target")
	}
	decodeState(t, call(`{"action":"tab_close","tabID":"`+second["tabID"].(string)+`"}`, true))
	if len(s.ControlActivities()) != 0 {
		t.Fatal("closing a tab advertised an unrelated fallback target")
	}
	decodeState(t, call(`{"action":"snapshot"}`, true))
	onlyActivity(t, s)
	decodeState(t, call(`{"action":"close"}`, false))
	if len(s.ControlActivities()) != 0 {
		t.Fatal("HUD survived closing the browser")
	}
}

func TestChromeActivitySharedTargetsAndNewTabHandoff(t *testing.T) {
	if os.Getenv("HOXI_BROWSER_TEST") != "1" {
		t.Skip("set HOXI_BROWSER_TEST=1 for desktop integration")
	}
	t.Setenv("HOXI_BROWSER_HEADLESS", "")
	started, complete := make(chan struct{}, 1), make(chan struct{})
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			started <- struct{}{}
			select {
			case <-complete:
			case <-r.Context().Done():
			}
		}
		_, _ = w.Write([]byte("<title>Test</title>"))
	}))
	defer page.Close()
	defer close(complete)
	s, _ := newProfileService(t)
	s.SetAgentToken("secret")
	s.SetDefaultWindowMode(true)
	s.SetProfileResolver(func(_, _ string) string { return "shared" })
	dir := t.TempDir()
	// A fresh agent navigation otherwise starts a private background browser.
	decodeState(t, request(t, s, dir, "ses_a", "action", `{"action":"mode","window":true}`, false))
	first := decodeState(t, request(t, s, dir, "ses_a", "action", `{"action":"navigate","url":"`+page.URL+`/private"}`, true))
	if first["mode"] != "window" {
		t.Fatalf("expected a shared Desktop Window, got %v", first["mode"])
	}
	id := first["tabID"].(string)
	assertIsolated := func() {
		t.Helper()
		for _, verb := range []string{"tab_select", "tab_close"} {
			if w := request(t, s, dir, "ses_b", "action", `{"action":"`+verb+`","tabID":"`+id+`"}`, true); w.Code != 409 {
				t.Fatalf("%s accepted another conversation's page: %d", verb, w.Code)
			}
		}
		if w := request(t, s, dir, "ses_b", "action", `{"action":"close"}`, true); w.Code != 409 {
			t.Fatal("closed a shared browser with private tabs")
		}
		if w := request(t, s, dir, "ses_b", "frame", "", true); w.Code != 404 {
			t.Fatal("agent frame leaked another conversation's page")
		}
		state := decodeState(t, request(t, s, dir, "ses_b", "state", "", true))
		if state["url"] != "" || len(state["tabs"].([]any)) != 0 {
			t.Fatal("agent state exposed private pages")
		}
	}
	assertIsolated()
	s.ForgetSession("ses_a")
	assertIsolated()
	result := make(chan int, 1)
	go func() {
		result <- request(t, s, dir, "ses_b", "action", `{"action":"navigate","url":"`+page.URL+`/slow"}`, true).Code
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("new tab did not start loading")
	}
	view := onlyActivity(t, s)
	if view.TabID == "" || view.TabID == id || view.SessionID != "ses_b" || !s.ControlFromDesktop(view.Handle, "take") || <-result == 200 {
		t.Fatalf("new tab not handed over: %+v", view)
	}
	state := decodeState(t, request(t, s, dir, "ses_b", "state", "", false))
	if state["manual"] != true || state["tabID"] != view.TabID || len(state["tabs"].([]any)) != 2 {
		t.Fatalf("takeover rolled back or switched tabs: %+v", state)
	}
	decodeState(t, request(t, s, dir, "ses_b", "action", `{"action":"control","manual":false}`, false))
	if state := decodeState(t, request(t, s, dir, "ses_b", "state", "", true)); state["tabID"] != view.TabID || len(state["tabs"].([]any)) != 1 {
		t.Fatalf("return lost tab ownership: %+v", state)
	}
}
