package gateway

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/computer"
	"github.com/hoxiai/hoxi/internal/overlay"
)

type fakeOverlayHost struct {
	mu         sync.Mutex
	supported  bool
	opened     map[string]overlay.OpenSpec
	updates    map[string][]overlay.UpdatePatch
	dispatched map[string][]string
	closed     []string
	handlers   map[string]overlay.MessageHandler
	openCount  map[string]int
}

func newFakeOverlayHost(supported bool) *fakeOverlayHost {
	return &fakeOverlayHost{
		supported:  supported,
		opened:     make(map[string]overlay.OpenSpec),
		updates:    make(map[string][]overlay.UpdatePatch),
		dispatched: make(map[string][]string),
		handlers:   make(map[string]overlay.MessageHandler),
		openCount:  make(map[string]int),
	}
}

func (f *fakeOverlayHost) Capabilities() overlay.Capabilities {
	return overlay.Capabilities{
		Supported:          f.supported,
		Platform:           "test",
		Transparent:        true,
		ClickThrough:       true,
		ExcludeFromCapture: true,
		AlwaysOnTop:        true,
		NativeDrag:         true,
	}
}

func (f *fakeOverlayHost) Open(spec overlay.OpenSpec) (overlay.State, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.supported {
		return overlay.State{}, overlay.ErrUnsupportedPlatform
	}
	f.opened[spec.Key] = spec
	f.openCount[spec.Key]++
	return overlay.State{Key: spec.Key, Open: true, Visible: true}, nil
}

func (f *fakeOverlayHost) Update(key string, patch overlay.UpdatePatch) (overlay.State, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.opened[key]; !ok {
		return overlay.State{}, overlay.ErrOverlayNotFound
	}
	f.updates[key] = append(f.updates[key], patch)
	return overlay.State{Key: key, Open: true}, nil
}

func (f *fakeOverlayHost) Close(key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.opened, key)
	f.closed = append(f.closed, key)
	return nil
}

func (f *fakeOverlayHost) Dispatch(key string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.opened[key]; !ok {
		return overlay.ErrOverlayNotFound
	}
	f.dispatched[key] = append(f.dispatched[key], string(raw))
	return nil
}

func (f *fakeOverlayHost) RegisterMessageHandler(key string, fn overlay.MessageHandler) func() {
	f.mu.Lock()
	f.handlers[key] = fn
	f.mu.Unlock()
	return func() {
		f.mu.Lock()
		delete(f.handlers, key)
		f.mu.Unlock()
	}
}

func (f *fakeOverlayHost) emitMessage(key, raw string) {
	f.mu.Lock()
	fn := f.handlers[key]
	f.mu.Unlock()
	if fn != nil {
		fn(key, raw)
	}
}

type slowComputerHost struct {
	*fakeOverlayHost
	opening chan struct{}
	proceed chan struct{}
}

func (h *slowComputerHost) Open(spec overlay.OpenSpec) (overlay.State, error) {
	close(h.opening)
	<-h.proceed
	return h.fakeOverlayHost.Open(spec)
}

func TestComputerHUDCloseDuringOpen(t *testing.T) {
	host := &slowComputerHost{newFakeOverlayHost(true), make(chan struct{}), make(chan struct{})}
	ctrl := newComputerHUDController(&Gateway{})
	ctrl.SetOverlayHost(host)
	opened := make(chan struct{})
	go func() {
		defer close(opened)
		ctrl.onGrantsChanged([]computer.Grant{{Scope: computer.Scope{SessionID: "ses_test", Directory: "/demo"}}})
	}()
	<-host.opening
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		ctrl.Close()
	}()
	close(host.proceed)
	<-opened
	<-closed
	if len(host.opened) != 0 || len(host.handlers) != 0 {
		t.Fatal("close left an orphaned HUD or message handler")
	}
}

func TestComputerHUDLifecycleActionsBeaconAndEmergencyStop(t *testing.T) {
	desktop := &grantDesktop{
		app: computer.App{
			ID:       "7:1",
			PID:      7,
			Name:     `Demo</script><img src=x>`,
			BundleID: "test.demo",
			Path:     "/Applications/Demo.app",
			Started:  "1",
		},
	}
	svc := computer.NewWithBackend(desktop)
	gw := &Gateway{computer: svc}
	gw.computerLocale = "zh-CN"
	var focusedDir, focusedSession string
	gw.SetDesktopFocusHandler(func(dir, sid string) {
		focusedDir = dir
		focusedSession = sid
	})
	gw.initComputerHUD()
	gw.computerHUD.beaconHoldDuration = 40 * time.Millisecond
	gw.computerHUD.emergencyDuration = 45 * time.Millisecond
	gw.computerHUD.beaconHideSettle = 0

	host := newFakeOverlayHost(true)
	gw.setComputerOverlayHost(host)
	defer gw.closeComputerHUD()

	scope := computer.Scope{SessionID: "ses_hud1", Directory: t.TempDir()}
	if _, err := svc.Authorize(context.Background(), scope, desktop.app.ID); err != nil {
		t.Fatalf("Authorize failed: %v", err)
	}

	// HUD should open automatically with capture exclusion, non-activating focus, and XSS-safe inline JSON.
	host.mu.Lock()
	hudSpec, hudOK := host.opened[computerHUDKey]
	host.mu.Unlock()
	if !hudOK {
		t.Fatal("expected computer.hud overlay to open on grant")
	}
	if !hudSpec.ExcludeFromCapture || hudSpec.Focusable || !hudSpec.AlwaysOnTop || hudSpec.ClickThrough {
		t.Fatalf("unexpected HUD overlay flags: %+v", hudSpec)
	}
	if strings.Contains(hudSpec.HTML, "</script><img") {
		t.Fatalf("expected inline JSON to escape closing script tags")
	}

	// Inspect message focuses desktop window and queues open-computer desktop intent.
	emit := func(action string, paused bool) {
		host.emitMessage(computerHUDKey, string(mustJSON(t, map[string]any{
			"action": action, "sessionID": scope.SessionID, "appID": desktop.app.ID,
			"controlID": svc.Current(scope).ControlID, "paused": paused,
		})))
	}
	emit("inspect", false)
	if focusedSession != scope.SessionID || focusedDir != scope.Directory {
		t.Fatalf("expected focus handler called with scope, got dir=%q sid=%q", focusedDir, focusedSession)
	}
	intent, ok := gw.ConsumeDesktopIntent()
	if !ok || intent.Action != DesktopIntentActionOpenComputer || intent.SessionID != scope.SessionID {
		t.Fatalf("expected open-computer desktop intent, got ok=%v intent=%+v", ok, intent)
	}

	// Foreground action beacon opens click-through without unlock badge, hides before foreground, and closes on idle.
	snap, err := svc.Observe(context.Background(), scope, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetExecutionMode(scope, computer.ExecutionModeForeground); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ExecuteAndObserve(context.Background(), scope, computer.Action{
		Action:        "click",
		ObservationID: snap.ObservationID,
		WindowID:      "win-1",
		ElementID:     1,
	}, false, false); err != nil {
		t.Fatalf("ExecuteAndObserve failed: %v", err)
	}
	host.mu.Lock()
	beaconSpec, beaconOK := host.opened[computerBeaconKey]
	host.mu.Unlock()
	if !beaconOK || !beaconSpec.ClickThrough || !beaconSpec.HideUnlockBadge || !beaconSpec.ExcludeFromCapture || !beaconSpec.AllowOffPrimary {
		t.Fatalf("unexpected beacon overlay flags: ok=%v spec=%+v", beaconOK, beaconSpec)
	}

	// Pause button from HUD pauses the active grant and updates the HUD via Dispatch.
	emit("pause", true)
	if cur := svc.Current(scope); cur == nil || !cur.Paused {
		t.Fatalf("expected grant paused via HUD message, got %+v", cur)
	}
	emit("pause", false)
	if cur := svc.Current(scope); cur == nil || cur.Paused {
		t.Fatalf("expected grant resumed via HUD message, got %+v", cur)
	}

	// Emergency stop transitions HUD smoothly without close+reopen flicker, then auto-closes.
	svc.TriggerEmergencyStop()
	if svc.Current(scope) != nil {
		t.Fatal("expected emergency stop to revoke all grants")
	}
	host.mu.Lock()
	hudOpenCount := host.openCount[computerHUDKey]
	_, stillOpenDuringNotice := host.opened[computerHUDKey]
	_, beaconClosed := host.opened[computerBeaconKey]
	dispatched := append([]string(nil), host.dispatched[computerHUDKey]...)
	host.mu.Unlock()
	if hudOpenCount != 1 || !stillOpenDuringNotice || beaconClosed {
		t.Fatalf("expected single HUD open with emergency notice and beacon closed: opens=%d hudOpen=%v beaconOpen=%v", hudOpenCount, stillOpenDuringNotice, beaconClosed)
	}
	if len(dispatched) == 0 || !strings.Contains(dispatched[len(dispatched)-1], `"emergencyNotice":true`) {
		t.Fatalf("expected emergencyNotice payload dispatched, got %v", dispatched)
	}

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		host.mu.Lock()
		_, open := host.opened[computerHUDKey]
		host.mu.Unlock()
		if !open {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	host.mu.Lock()
	_, openAfterTTL := host.opened[computerHUDKey]
	host.mu.Unlock()
	if openAfterTTL {
		t.Fatal("expected HUD to auto-close after emergency stop notice TTL")
	}

	// Re-grant and test explicit Stop button from HUD closes immediately without emergency notice.
	if _, err := svc.Authorize(context.Background(), scope, desktop.app.ID); err != nil {
		t.Fatal(err)
	}
	host.emitMessage(computerHUDKey, `{"action":"stop"}`)
	host.mu.Lock()
	_, openAfterStop := host.opened[computerHUDKey]
	host.mu.Unlock()
	if svc.Current(scope) != nil || openAfterStop {
		t.Fatalf("expected immediate HUD close on stop button: grant=%+v open=%v", svc.Current(scope), openAfterStop)
	}
}
