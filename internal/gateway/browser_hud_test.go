package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/browser"
	"github.com/hoxiai/hoxi/internal/overlay"
)

func TestBrowserActivityLabels(t *testing.T) {
	g := &Gateway{}
	a := browser.Activity{Engine: "edge", Host: "ex\u202eample.org\n", TabID: "123456789", SessionID: "ses_owner", Directory: "/private", Handle: "opaque", Running: true}
	row := g.browserRow(a)
	if row.Session != "ses_owner" || row.Target != "Edge · example.org #123456" || row.Status != "active" || row.Handle != "opaque" {
		t.Fatalf("incorrect labels: %+v", row)
	}
	a.Waiting = true
	if g.browserRow(a).Status != "waiting" {
		t.Fatal("dialog blocked but not visible")
	}
	a.Manual = true
	if g.browserRow(a).Status != "manual" {
		t.Fatal("manual control must take precedence")
	}
	a.Pending = true
	if g.browserRow(a).Status != "pending" {
		t.Fatal("pending handoff must take precedence")
	}
}

func TestBrowserHUDResizedX(t *testing.T) {
	area := overlay.Rect{X: 0, Y: 25, Width: 1440, Height: 875}
	cases := []struct {
		name   string
		cur    overlay.Rect
		target int
		area   overlay.Rect
		want   int
	}{
		{
			name:   "center shrink",
			cur:    overlay.Rect{X: 450, Y: 43, Width: 540, Height: 52},
			target: 168,
			area:   area,
			want:   636,
		},
		{
			name:   "center expand round trip",
			cur:    overlay.Rect{X: 636, Y: 43, Width: 168, Height: 52},
			target: 540,
			area:   area,
			want:   450,
		},
		{
			name:   "left edge shrink stays left anchored",
			cur:    overlay.Rect{X: 18, Y: 43, Width: 540, Height: 52},
			target: 168,
			area:   area,
			want:   18,
		},
		{
			name:   "left edge expand stays left anchored",
			cur:    overlay.Rect{X: 18, Y: 43, Width: 168, Height: 52},
			target: 540,
			area:   area,
			want:   18,
		},
		{
			name:   "right edge shrink stays right anchored",
			cur:    overlay.Rect{X: 882, Y: 43, Width: 540, Height: 52},
			target: 168,
			area:   area,
			want:   1254,
		},
		{
			name:   "right edge expand stays right anchored",
			cur:    overlay.Rect{X: 1254, Y: 43, Width: 168, Height: 52},
			target: 540,
			area:   area,
			want:   882,
		},
		{
			name:   "near left edge center expand clamps to work area",
			cur:    overlay.Rect{X: 100, Y: 43, Width: 168, Height: 52},
			target: 540,
			area:   area,
			want:   0,
		},
		{
			name:   "near right edge center expand clamps to work area",
			cur:    overlay.Rect{X: 1170, Y: 43, Width: 168, Height: 52},
			target: 540,
			area:   area,
			want:   900,
		},
		{
			name:   "secondary monitor stays off-primary centered",
			cur:    overlay.Rect{X: 1900, Y: 43, Width: 540, Height: 52},
			target: 168,
			area:   area,
			want:   2086,
		},
		{
			name:   "narrow work area clamps to origin",
			cur:    overlay.Rect{X: 40, Y: 43, Width: 168, Height: 52},
			target: 540,
			area:   overlay.Rect{X: 10, Y: 0, Width: 400, Height: 800},
			want:   10,
		},
	}
	for _, tc := range cases {
		if got := browserHUDResizedX(tc.cur, tc.target, tc.area); got != tc.want {
			t.Fatalf("%s: got x=%d want %d", tc.name, got, tc.want)
		}
	}
}

type browserFixtureHost struct {
	mu          sync.Mutex
	workArea    overlay.Rect
	savedBounds *overlay.Rect
	openState   *overlay.State

	handler chan overlay.MessageHandler
	opened  chan overlay.OpenSpec
	resized chan overlay.Rect
	updates chan browserHUDPayload
	closed  chan string
}

func newBrowserFixtureHost() *browserFixtureHost {
	return &browserFixtureHost{
		workArea: overlay.Rect{X: 0, Y: 25, Width: 1440, Height: 875},
		handler:  make(chan overlay.MessageHandler, 2),
		opened:   make(chan overlay.OpenSpec, 8),
		resized:  make(chan overlay.Rect, 16),
		updates:  make(chan browserHUDPayload, 64),
		closed:   make(chan string, 8),
	}
}

func (f *browserFixtureHost) RegisterMessageHandler(_ string, fn overlay.MessageHandler) func() {
	f.handler <- fn
	return func() {}
}

func (f *browserFixtureHost) PrimaryWorkArea() overlay.Rect {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.workArea
}

func (f *browserFixtureHost) Open(spec overlay.OpenSpec) (overlay.State, error) {
	f.mu.Lock()
	var saved *overlay.Rect
	if f.savedBounds != nil {
		cp := *f.savedBounds
		saved = &cp
	}
	bounds := overlay.ResolveInitialBounds(f.workArea, spec, saved)
	st := overlay.State{Key: spec.Key, Title: spec.Title, Open: true, Visible: true, Bounds: bounds}
	f.openState = &st
	if spec.RememberBounds {
		cp := bounds
		f.savedBounds = &cp
	}
	f.mu.Unlock()
	f.opened <- spec
	return st, nil
}

func (f *browserFixtureHost) Update(key string, patch overlay.UpdatePatch) (overlay.State, error) {
	f.mu.Lock()
	if f.openState == nil || f.openState.Key != key {
		f.mu.Unlock()
		return overlay.State{}, overlay.ErrOverlayNotFound
	}
	st := *f.openState
	if patch.X != nil {
		st.Bounds.X = *patch.X
	}
	if patch.Y != nil {
		st.Bounds.Y = *patch.Y
	}
	if patch.Width != nil {
		st.Bounds.Width = *patch.Width
	}
	if patch.Height != nil {
		st.Bounds.Height = *patch.Height
	}
	f.openState = &st
	cp := st.Bounds
	f.savedBounds = &cp
	f.mu.Unlock()
	f.resized <- st.Bounds
	return st, nil
}

func (f *browserFixtureHost) Get(key string) (overlay.State, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.openState == nil || f.openState.Key != key {
		return overlay.State{}, false
	}
	return *f.openState, true
}

func (f *browserFixtureHost) setDraggedBounds(bounds overlay.Rect) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.openState != nil {
		f.openState.Bounds = bounds
	}
	cp := bounds
	f.savedBounds = &cp
}

func (f *browserFixtureHost) Dispatch(_ string, payload any) error {
	f.updates <- payload.(browserHUDPayload)
	return nil
}

func (f *browserFixtureHost) Close(key string) error {
	f.mu.Lock()
	f.openState = nil
	f.mu.Unlock()
	f.closed <- key
	return nil
}

type fakeBrowserHUDSource struct {
	mu         sync.Mutex
	changes    chan struct{}
	activities []browser.Activity
	commands   chan [2]string
}

func newFakeBrowserHUDSource() *fakeBrowserHUDSource {
	return &fakeBrowserHUDSource{
		changes:  make(chan struct{}, 8),
		commands: make(chan [2]string, 8),
	}
}

func (s *fakeBrowserHUDSource) ControlChanges() <-chan struct{} { return s.changes }

func (s *fakeBrowserHUDSource) ControlActivities() []browser.Activity {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]browser.Activity(nil), s.activities...)
}

func (s *fakeBrowserHUDSource) ControlFromDesktop(handle, command string) bool {
	s.commands <- [2]string{handle, command}
	return true
}

func (s *fakeBrowserHUDSource) set(list ...browser.Activity) {
	s.mu.Lock()
	s.activities = append([]browser.Activity(nil), list...)
	s.mu.Unlock()
	select {
	case s.changes <- struct{}{}:
	default:
	}
}

func TestBrowserHUDCollapseLifecycleAndAttention(t *testing.T) {
	src := newFakeBrowserHUDSource()
	host := newBrowserFixtureHost()
	h := &browserHUD{stop: make(chan struct{}), done: make(chan struct{})}
	go h.runLoop(&Gateway{}, src, host)
	defer func() { close(h.stop); <-h.done }()

	send := <-host.handler
	waitPayload := func(match func(browserHUDPayload) bool) browserHUDPayload {
		t.Helper()
		deadline := time.After(3 * time.Second)
		for {
			select {
			case p := <-host.updates:
				if match(p) {
					return p
				}
			case <-deadline:
				t.Fatal("timed out waiting for expected HUD payload")
			}
		}
	}
	waitResize := func() overlay.Rect {
		t.Helper()
		select {
		case r := <-host.resized:
			return r
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for HUD resize")
			return overlay.Rect{}
		}
	}

	act := browser.Activity{Handle: "h1", SessionID: "ses_1", Engine: "link", Host: "example.com", TabID: "42", Running: true, Updated: time.Now()}
	src.set(act)

	spec := <-host.opened
	if spec.Width != browserHUDExpandedWidth || spec.MinWidth != browserHUDCollapsedWidth || spec.Height != browserHUDHeight {
		t.Fatalf("unexpected open spec: %+v", spec)
	}
	first := waitPayload(func(p browserHUDPayload) bool { return len(p.Rows) == 1 })
	if first.Collapsed || first.Rows[0].Status != "active" {
		t.Fatalf("unexpected initial payload: %+v", first)
	}

	// Negative security paths: wrong key, oversized payload, unknown command are ignored.
	send("other.key", `{"command":"collapse"}`)
	send(browserHUDKey, `{"command":"collapse","pad":"`+strings.Repeat("x", 260)+`"}`)
	send(browserHUDKey, `{"id":"h1","command":"eval"}`)
	select {
	case r := <-host.resized:
		t.Fatalf("rejected message resized HUD: %+v", r)
	case cmd := <-src.commands:
		t.Fatalf("rejected message sent command: %+v", cmd)
	case <-time.After(60 * time.Millisecond):
	}

	// Collapse at default top-center (X=450, W=540 -> X=636, W=168).
	send(browserHUDKey, `{"command":"collapse"}`)
	if r := waitResize(); r.Width != browserHUDCollapsedWidth || r.X != 636 {
		t.Fatalf("unexpected collapsed bounds: %+v", r)
	}
	if p := waitPayload(func(p browserHUDPayload) bool { return p.Collapsed }); !p.Collapsed {
		t.Fatalf("expected collapsed payload: %+v", p)
	}

	// Manual mode preserves collapsed state rather than popping back open.
	act.Running = false
	act.Manual = true
	src.set(act)
	p := waitPayload(func(p browserHUDPayload) bool { return len(p.Rows) == 1 && p.Rows[0].Status == "manual" })
	if !p.Collapsed {
		t.Fatalf("manual mode must preserve collapsed state: %+v", p)
	}

	// Drag collapsed pill to right edge, then expand: expands leftward anchored to right edge.
	host.setDraggedBounds(overlay.Rect{X: 1254, Y: 43, Width: browserHUDCollapsedWidth, Height: browserHUDHeight})
	send(browserHUDKey, `{"command":"expand"}`)
	if r := waitResize(); r.Width != browserHUDExpandedWidth || r.X != 882 {
		t.Fatalf("expected right-anchored expand to X=882 W=540, got %+v", r)
	}
	waitPayload(func(p browserHUDPayload) bool { return !p.Collapsed })

	// Collapse back to right edge, close on empty activity, then reopen: remembers collapsed within session.
	send(browserHUDKey, `{"command":"collapse"}`)
	if r := waitResize(); r.Width != browserHUDCollapsedWidth || r.X != 1254 {
		t.Fatalf("expected right-anchored collapse to X=1254 W=168, got %+v", r)
	}
	waitPayload(func(p browserHUDPayload) bool { return p.Collapsed })

	src.set()
	select {
	case <-host.closed:
	case <-time.After(3 * time.Second):
		t.Fatal("HUD did not close when activities cleared")
	}

	act.Manual = false
	act.Running = true
	src.set(act)
	reopenSpec := <-host.opened
	if reopenSpec.Width != browserHUDCollapsedWidth {
		t.Fatalf("expected reopen to preserve collapsed width %d, got %d", browserHUDCollapsedWidth, reopenSpec.Width)
	}
	if p := waitPayload(func(p browserHUDPayload) bool { return len(p.Rows) == 1 }); !p.Collapsed {
		t.Fatalf("expected reopened HUD to remain collapsed: %+v", p)
	}

	// A blocking JS dialog (waiting) auto-expands the HUD so the user sees it.
	act.Waiting = true
	src.set(act)
	if r := waitResize(); r.Width != browserHUDExpandedWidth || r.X != 882 {
		t.Fatalf("waiting dialog must auto-expand cleanly, got %+v", r)
	}
	if p := waitPayload(func(p browserHUDPayload) bool { return len(p.Rows) == 1 && p.Rows[0].Status == "waiting" }); p.Collapsed {
		t.Fatalf("expected auto-expanded payload on waiting dialog: %+v", p)
	}

	// If the user explicitly collapses while the SAME waiting dialog remains open, keep it collapsed.
	send(browserHUDKey, `{"command":"collapse"}`)
	if r := waitResize(); r.Width != browserHUDCollapsedWidth {
		t.Fatalf("expected re-collapse during same waiting dialog, got %+v", r)
	}
	waitPayload(func(p browserHUDPayload) bool { return p.Collapsed })
	act.Host = "still-waiting.example"
	src.set(act)
	p = waitPayload(func(p browserHUDPayload) bool {
		return len(p.Rows) == 1 && strings.Contains(p.Rows[0].Target, "still-waiting.example")
	})
	if !p.Collapsed {
		t.Fatalf("same waiting dialog must not force re-expand after manual collapse: %+v", p)
	}

	// Once waiting clears and a new dialog opens later, auto-expand triggers again.
	act.Waiting = false
	src.set(act)
	waitPayload(func(p browserHUDPayload) bool { return len(p.Rows) == 1 && p.Rows[0].Status == "active" && p.Collapsed })
	act.Waiting = true
	src.set(act)
	if r := waitResize(); r.Width != browserHUDExpandedWidth {
		t.Fatalf("new waiting dialog must auto-expand again, got %+v", r)
	}
	waitPayload(func(p browserHUDPayload) bool {
		return len(p.Rows) == 1 && p.Rows[0].Status == "waiting" && !p.Collapsed
	})

	// Compact stop button while collapsed still forwards stop to ControlFromDesktop.
	send(browserHUDKey, `{"command":"collapse"}`)
	waitResize()
	waitPayload(func(p browserHUDPayload) bool { return p.Collapsed })
	send(browserHUDKey, `{"id":"h1","command":"stop"}`)
	select {
	case cmd := <-src.commands:
		if cmd != [2]string{"h1", "stop"} {
			t.Fatalf("unexpected stop command: %+v", cmd)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("compact stop did not reach ControlFromDesktop")
	}
}

func TestBrowserHUDRestartRestoresExpandedWidthFromPersistedCollapsedBounds(t *testing.T) {
	src := newFakeBrowserHUDSource()
	host := newBrowserFixtureHost()
	// Simulate overlay-state.json holding a collapsed right-docked pill from a previous run.
	saved := overlay.Rect{X: 1254, Y: 43, Width: browserHUDCollapsedWidth, Height: browserHUDHeight}
	host.savedBounds = &saved

	h := &browserHUD{stop: make(chan struct{}), done: make(chan struct{})}
	go h.runLoop(&Gateway{}, src, host)
	defer func() { close(h.stop); <-h.done }()
	<-host.handler

	src.set(browser.Activity{Handle: "h_restart", SessionID: "ses_r", Engine: "chrome", Host: "localhost", TabID: "1", Running: true, Updated: time.Now()})
	<-host.opened

	select {
	case r := <-host.resized:
		if r.Width != browserHUDExpandedWidth || r.X != 882 || r.Y != 43 {
			t.Fatalf("expected restart to restore expanded width anchored to right edge (X=882 W=540), got %+v", r)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("restart did not resize persisted collapsed width back to expanded width")
	}
	select {
	case p := <-host.updates:
		if p.Collapsed {
			t.Fatalf("fresh HUD instance should open expanded: %+v", p)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("missing initial dispatch after restart")
	}
}

// Real browser, isolated host bridge: exercise the HUD document and both
// directions of its native protocol without needing to take over the desktop.
func TestBrowserHUDChromeBridge(t *testing.T) {
	if os.Getenv("HOXI_BROWSER_TEST") != "1" {
		t.Skip("set HOXI_BROWSER_TEST=1 for Chrome integration")
	}
	t.Setenv("HOXI_BROWSER_HEADLESS", "")
	s := browser.New()
	defer s.Close()
	s.SetAgentToken("fixture")
	s.SetDefaultWindowMode(true)
	s.SetProfileRoot(filepath.Join(t.TempDir(), "profile"))
	mux := http.NewServeMux()
	s.RegisterRoutes(mux)
	endpoint := "http://localhost/api/hoxi/browser/action?sessionID=ses_hud&directory=" + url.QueryEscape(t.TempDir())
	action := func(payload browser.Action, agent bool) map[string]any {
		t.Helper()
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(string(raw)))
		req.Header.Set("Content-Type", "application/json")
		if agent {
			req.Header.Set("X-Hoxi-Agent", "true")
			req.Header.Set("Authorization", "Bearer fixture")
		} else {
			req.Header.Set("Origin", "wails://wails.localhost")
		}
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		var result map[string]any
		if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &result) != nil {
			t.Fatal(res.Code, res.Body.String())
		}
		return result
	}
	f := newBrowserFixtureHost()
	h := &browserHUD{stop: make(chan struct{}), done: make(chan struct{})}
	go h.run(&Gateway{browser: s}, f)
	defer func() { close(h.stop); <-h.done }()
	send := <-f.handler
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(strings.Replace(browserHUDHTML, "<script>", `<script>window.webkit={messageHandlers:{hoxiOverlay:{postMessage:m=>window.last=m}}};`, 1)))
	}))
	defer page.Close()
	action(browser.Action{Action: "navigate", URL: page.URL + "/secret?credential=private"}, true)
	select {
	case spec := <-f.opened:
		if spec.Key != browserHUDKey || !spec.ExcludeFromCapture || spec.Focusable || !spec.AlwaysOnTop {
			t.Fatal("invalid native window settings")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("HUD did not open")
	}
	// Exercise the actual document using a synthetic ID; real capabilities
	// are only sent to the native bridge, never a Chrome tab.
	eval := `(()=>{window.__hoxiOverlayReceive({rows:[{id:'fixture',status:'active',session:'<img src=x>',target:'Chrome'}],collapsed:false});document.querySelector('#control').click();const take=JSON.parse(window.last).command;document.querySelector('#toggle').click();const collapse=JSON.parse(window.last).command;window.__hoxiOverlayReceive({rows:[{id:'fixture',status:'active',session:'<img src=x>',target:'Chrome'}],collapsed:true});const isCollapsed=document.querySelector('main').dataset.collapsed;document.querySelector('#toggle').click();const expand=JSON.parse(window.last).command;return [document.images.length,take,collapse,isCollapsed,expand].join(':')})()`
	if result := action(browser.Action{Action: "evaluate", Text: eval}, true); !strings.Contains(result["result"].(string), "0:take:collapse:true:expand") {
		t.Fatalf("HUD document protocol mismatch: %v", result)
	}
	view := func(mode string) browserHUDRow {
		deadline := time.After(3 * time.Second)
		for {
			select {
			case p := <-f.updates:
				if len(p.Rows) == 1 && p.Rows[0].Status == mode {
					return p.Rows[0]
				}
			case <-deadline:
				t.Fatalf("missing %s state", mode)
			}
		}
	}
	row := view("recent")
	if strings.Contains(row.Target, "secret") || !strings.Contains(row.Target, "127.0.0.1") {
		t.Fatalf("incorrect domain %q", row.Target)
	}
	send(browserHUDKey, `{"id":"`+row.Handle+`","command":"take"}`)
	manual := view("manual")
	send(browserHUDKey, `{"id":"`+manual.Handle+`","command":"stop"}`)
	select {
	case <-f.closed:
	case <-time.After(3 * time.Second):
		t.Fatal("stop did not remove the control strip")
	}
	action(browser.Action{Action: "close"}, false)
}
