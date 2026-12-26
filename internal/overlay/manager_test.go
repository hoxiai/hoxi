package overlay

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

type fakeDriver struct {
	mu         sync.Mutex
	caps       Capabilities
	workArea   Rect
	cb         driverCallbacks
	opened     map[string]driverOpenParams
	drags      []string
	dispatched map[string][]string
}

func newFakeDriver() *fakeDriver {
	return &fakeDriver{
		caps: Capabilities{
			Supported:          true,
			Platform:           "test",
			Transparent:        true,
			ClickThrough:       true,
			ExcludeFromCapture: true,
			AlwaysOnTop:        true,
			NativeDrag:         true,
		},
		workArea:   Rect{X: 0, Y: 25, Width: 1440, Height: 875},
		opened:     make(map[string]driverOpenParams),
		dispatched: make(map[string][]string),
	}
}

func (f *fakeDriver) Capabilities() Capabilities { return f.caps }
func (f *fakeDriver) PrimaryWorkArea() Rect      { return f.workArea }
func (f *fakeDriver) SetCallbacks(cb driverCallbacks) {
	f.mu.Lock()
	f.cb = cb
	f.mu.Unlock()
}
func (f *fakeDriver) OpenOrUpdate(p driverOpenParams) error {
	f.mu.Lock()
	f.opened[p.Key] = p
	f.mu.Unlock()
	return nil
}
func (f *fakeDriver) Update(p driverOpenParams, _ bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.opened[p.Key]; !ok {
		return ErrOverlayNotFound
	}
	f.opened[p.Key] = p
	return nil
}
func (f *fakeDriver) Close(key string) error {
	f.mu.Lock()
	delete(f.opened, key)
	f.mu.Unlock()
	return nil
}
func (f *fakeDriver) StartDrag(key string) error {
	f.mu.Lock()
	f.drags = append(f.drags, key)
	f.mu.Unlock()
	return nil
}
func (f *fakeDriver) DispatchJSON(key string, rawJSON string) error {
	f.mu.Lock()
	f.dispatched[key] = append(f.dispatched[key], rawJSON)
	f.mu.Unlock()
	return nil
}

func TestResolveInitialBoundsAndClamping(t *testing.T) {
	area := Rect{X: 0, Y: 25, Width: 1440, Height: 875}
	got := ResolveInitialBounds(area, OpenSpec{
		Width:     680,
		Height:    220,
		Placement: PlacementTopCenter,
	}, nil)
	if got.X != 380 || got.Y != 43 || got.Width != 680 || got.Height != 220 {
		t.Fatalf("unexpected top-center bounds: %+v", got)
	}

	// Off-screen saved bounds must fall back onto visible primary work area.
	offscreen := Rect{X: 5000, Y: 5000, Width: 600, Height: 200}
	restored := ResolveInitialBounds(area, OpenSpec{
		Width:          680,
		Height:         220,
		Placement:      PlacementBottomCenter,
		RememberBounds: true,
	}, &offscreen)
	if !rectsIntersectEnough(restored, area) {
		t.Fatalf("expected off-screen bounds to be re-anchored, got %+v", restored)
	}
	if restored.Width != 600 || restored.Height != 200 {
		t.Fatalf("expected saved size to be preserved within clamps, got %+v", restored)
	}
}

func TestManagerLifecyclePersistenceAndEvents(t *testing.T) {
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "overlay-state.json")
	drv := newFakeDriver()
	mgr := newManagerWithDriver(drv, stateFile)
	if got := mgr.PrimaryWorkArea(); got != drv.workArea {
		t.Fatalf("unexpected PrimaryWorkArea: got %+v want %+v", got, drv.workArea)
	}

	events, unsub := mgr.Subscribe()
	defer unsub()

	st, err := mgr.Open(OpenSpec{
		Key:                "app:demo:prompter",
		Title:              "Prompter",
		HTML:               "<!doctype html><html><body>Hi</body></html>",
		Width:              640,
		Height:             200,
		MinWidth:           320,
		MinHeight:          100,
		MaxWidth:           1000,
		MaxHeight:          500,
		Placement:          PlacementTopCenter,
		AlwaysOnTop:        true,
		ExcludeFromCapture: true,
		Resizable:          true,
		Opacity:            0.92,
		RememberBounds:     true,
	})
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	if !st.Open || !st.ExcludeFromCapture || !st.AlwaysOnTop || st.Opacity != 0.92 {
		t.Fatalf("unexpected opened state: %+v", st)
	}

	select {
	case ev := <-events:
		if ev.Type != EventOpened || ev.Key != "app:demo:prompter" {
			t.Fatalf("unexpected event: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for opened event")
	}

	// Simulate user dragging the floating window; bounds should persist to disk.
	moved := Rect{X: 240, Y: 80, Width: 700, Height: 240}
	drv.cb.onBoundsChanged("app:demo:prompter", moved)
	select {
	case ev := <-events:
		if ev.Type != EventBounds || ev.State == nil || ev.State.Bounds != moved {
			t.Fatalf("unexpected bounds event: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for bounds event")
	}

	// Toggle click-through lock, verify drag is suppressed while locked, then unlock via native badge.
	locked := true
	st, err = mgr.Update("app:demo:prompter", UpdatePatch{ClickThrough: &locked})
	if err != nil || !st.ClickThrough {
		t.Fatalf("expected clickThrough=true, got %+v err=%v", st, err)
	}
	if err := mgr.StartDrag("app:demo:prompter"); err != nil {
		t.Fatalf("StartDrag while locked should be no-op, got %v", err)
	}
	if len(drv.drags) != 0 {
		t.Fatalf("expected drag suppressed while locked, got %v", drv.drags)
	}
	drv.cb.onClickThroughChanged("app:demo:prompter", false)
	if got, ok := mgr.Get("app:demo:prompter"); !ok || got.ClickThrough {
		t.Fatalf("expected unlocked state after native unlock callback, got %+v", got)
	}
	if err := mgr.StartDrag("app:demo:prompter"); err != nil || len(drv.drags) != 1 {
		t.Fatalf("expected drag after unlock, drags=%v err=%v", drv.drags, err)
	}

	// Dispatch JSON and verify guest message forwarding.
	var gotMsg string
	mgr.SetMessageHandler(func(key, rawJSON string) {
		gotMsg = key + ":" + rawJSON
	})
	if err := mgr.Dispatch("app:demo:prompter", map[string]any{"hello": "world"}); err != nil {
		t.Fatalf("Dispatch failed: %v", err)
	}
	if len(drv.dispatched["app:demo:prompter"]) != 1 {
		t.Fatalf("expected 1 dispatched payload")
	}
	drv.cb.onMessage("app:demo:prompter", `{"ok":true}`)
	if gotMsg != `app:demo:prompter:{"ok":true}` {
		t.Fatalf("unexpected forwarded message: %q", gotMsg)
	}

	// Re-open on a fresh Manager and verify remembered bounds restored from overlay-state.json.
	if err := mgr.Close("app:demo:prompter"); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	mgr2 := newManagerWithDriver(newFakeDriver(), stateFile)
	st2, err := mgr2.Open(OpenSpec{
		Key:            "app:demo:prompter",
		HTML:           "<html></html>",
		Width:          640,
		Height:         200,
		MinWidth:       320,
		MinHeight:      100,
		MaxWidth:       1000,
		MaxHeight:      500,
		RememberBounds: true,
	})
	if err != nil {
		t.Fatalf("second Open failed: %v", err)
	}
	if st2.Bounds != moved {
		t.Fatalf("expected persisted bounds %+v, got %+v", moved, st2.Bounds)
	}

	// ResetBounds clears saved bounds and re-anchors.
	st3, err := mgr2.Update("app:demo:prompter", UpdatePatch{ResetBounds: true})
	if err != nil {
		t.Fatalf("ResetBounds failed: %v", err)
	}
	if st3.Bounds.Width != 640 || st3.Bounds.Height != 200 {
		t.Fatalf("expected default bounds after reset, got %+v", st3.Bounds)
	}
}

func TestManagerValidationLimitAndCorruptStateRecovery(t *testing.T) {
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "overlay-state.json")
	if err := os.WriteFile(stateFile, []byte("{corrupt-json"), 0o600); err != nil {
		t.Fatal(err)
	}

	drv := newFakeDriver()
	mgr := newManagerWithDriver(drv, stateFile)

	// Invalid key rejected.
	if _, err := mgr.Open(OpenSpec{Key: "../escape", HTML: "<html></html>"}); !errors.Is(err, ErrInvalidOverlayKey) {
		t.Fatalf("expected ErrInvalidOverlayKey, got %v", err)
	}
	// Empty HTML rejected.
	if _, err := mgr.Open(OpenSpec{Key: "valid:id", HTML: ""}); !errors.Is(err, ErrInvalidOverlaySpec) {
		t.Fatalf("expected ErrInvalidOverlaySpec for empty HTML, got %v", err)
	}

	// Max active overlay limit enforced.
	for i := 0; i < MaxActiveOverlays; i++ {
		key := "app:limit:" + string(rune('a'+i))
		if _, err := mgr.Open(OpenSpec{Key: key, HTML: "<html></html>", RememberBounds: true}); err != nil {
			t.Fatalf("Open %d failed: %v", i, err)
		}
	}
	if _, err := mgr.Open(OpenSpec{Key: "app:limit:overflow", HTML: "<html></html>"}); !errors.Is(err, ErrOverlayLimitReached) {
		t.Fatalf("expected ErrOverlayLimitReached, got %v", err)
	}

	// Corrupt state file should have been backed up and cleanly rewritten.
	matches, _ := filepath.Glob(filepath.Join(dir, "overlay-state.json.corrupt.*.bak"))
	if len(matches) != 1 {
		t.Fatalf("expected corrupt state backup, matches=%v", matches)
	}

	// CloseByPrefix removes only matching prefix.
	mgr.CloseByPrefix("app:limit:a")
	if len(mgr.List("app:limit:")) != MaxActiveOverlays-1 {
		t.Fatalf("expected %d remaining overlays", MaxActiveOverlays-1)
	}
	mgr.EmitMessage("app:limit:b", json.RawMessage(`{"ping":1}`))
	mgr.CloseAll()
	if len(mgr.List("")) != 0 {
		t.Fatalf("expected 0 overlays after CloseAll")
	}
}

func TestRegisterMessageHandlerCoexistsWithFallbackAndSpecFlags(t *testing.T) {
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "overlay-state.json")
	drv := newFakeDriver()
	mgr := newManagerWithDriver(drv, stateFile)

	var fallbackMsgs []string
	var hudMsgs []string
	mgr.SetMessageHandler(func(key, raw string) {
		fallbackMsgs = append(fallbackMsgs, key+":"+raw)
	})
	unreg := mgr.RegisterMessageHandler("computer.hud", func(key, raw string) {
		hudMsgs = append(hudMsgs, key+":"+raw)
	})

	drv.cb.onMessage("computer.hud", `{"action":"stop"}`)
	drv.cb.onMessage("ext.panel", `{"action":"ping"}`)
	if len(hudMsgs) != 1 || hudMsgs[0] != `computer.hud:{"action":"stop"}` {
		t.Fatalf("unexpected keyed handler messages: %v", hudMsgs)
	}
	if len(fallbackMsgs) != 1 || fallbackMsgs[0] != `ext.panel:{"action":"ping"}` {
		t.Fatalf("expected keyed message not to leak to fallback; fallback=%v", fallbackMsgs)
	}

	unreg()
	drv.cb.onMessage("computer.hud", `{"action":"after-unreg"}`)
	if len(fallbackMsgs) != 2 {
		t.Fatalf("expected message to reach fallback after unregister, got %v", fallbackMsgs)
	}

	offX, offY := 2400, 300
	st, err := mgr.Open(OpenSpec{
		Key:                "computer.beacon",
		HTML:               "<html></html>",
		X:                  &offX,
		Y:                  &offY,
		Width:              120,
		Height:             48,
		ClickThrough:       true,
		HideUnlockBadge:    true,
		ExcludeFromCapture: true,
		AllowOffPrimary:    true,
	})
	if err != nil {
		t.Fatalf("Open beacon failed: %v", err)
	}
	if st.Bounds.X != offX || st.Bounds.Y != offY {
		t.Fatalf("expected AllowOffPrimary to preserve explicit multi-monitor coords, got %+v", st.Bounds)
	}
	if !drv.opened["computer.beacon"].HideUnlockBadge {
		t.Fatalf("expected HideUnlockBadge to propagate to driver params")
	}
}
