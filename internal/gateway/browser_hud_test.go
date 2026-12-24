package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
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

type browserFixtureHost struct {
	handler chan overlay.MessageHandler
	opened  chan overlay.OpenSpec
	updates chan []browserHUDRow
	closed  chan string
}

func (f *browserFixtureHost) RegisterMessageHandler(_ string, fn overlay.MessageHandler) func() {
	f.handler <- fn
	return func() {}
}
func (f *browserFixtureHost) Open(spec overlay.OpenSpec) (overlay.State, error) {
	f.opened <- spec
	return overlay.State{}, nil
}
func (f *browserFixtureHost) Dispatch(_ string, payload any) error {
	f.updates <- payload.([]browserHUDRow)
	return nil
}
func (f *browserFixtureHost) Close(key string) error {
	f.closed <- key
	return nil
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
	f := &browserFixtureHost{make(chan overlay.MessageHandler, 1), make(chan overlay.OpenSpec, 2), make(chan []browserHUDRow, 64), make(chan string, 2)}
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
	eval := `(()=>{window.__hoxiOverlayReceive([{id:'fixture',status:'active',session:'<img src=x>',target:'Chrome'}]);document.querySelector('#control').click();return document.images.length+':'+JSON.parse(window.last).command})()`
	if result := action(browser.Action{Action: "evaluate", Text: eval}, true); !strings.Contains(result["result"].(string), "0:take") {
		t.Fatalf("HUD document did not send takeover: %v", result)
	}
	view := func(mode string) browserHUDRow {
		deadline := time.After(3 * time.Second)
		for {
			select {
			case rows := <-f.updates:
				if len(rows) == 1 && rows[0].Status == mode {
					return rows[0]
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
