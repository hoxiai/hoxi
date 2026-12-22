package computer

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type hookTestDesktop struct {
	mu           sync.Mutex
	app          App
	windows      []Window
	elements     []Element
	image        string
	armCalls     int
	disarmCalls  int
	triggerFn    func()
	releaseCalls []string
	freshAfters  []time.Time
	inputs       []Action
	idleDur      time.Duration
	cursorX      float64
	cursorY      float64
	hasCursor    bool
	onInput      func(Action)
}

func (d *hookTestDesktop) Permissions(context.Context, string) (Permissions, error) {
	return Permissions{Supported: true, Accessibility: true, ScreenRecording: true, SemanticSupported: true}, nil
}

func (d *hookTestDesktop) Apps(context.Context) ([]App, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return []App{d.app}, nil
}

func (d *hookTestDesktop) Inspect(_ context.Context, _ App, _ string, image bool) (Snapshot, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	img := ""
	if image {
		img = d.image
	}
	return Snapshot{
		WindowID:         "win-1",
		Windows:          append([]Window(nil), d.windows...),
		Elements:         append([]Element(nil), d.elements...),
		ElementsComplete: true,
		Image:            img,
		Width:            600,
		Height:           400,
	}, nil
}

func (d *hookTestDesktop) InspectFresh(ctx context.Context, app App, window string, image bool, freshAfter time.Time) (Snapshot, error) {
	d.mu.Lock()
	d.freshAfters = append(d.freshAfters, freshAfter)
	d.mu.Unlock()
	return d.Inspect(ctx, app, window, image)
}

func (d *hookTestDesktop) ReleaseCaptureCache(windowID string) {
	d.mu.Lock()
	d.releaseCalls = append(d.releaseCalls, windowID)
	d.mu.Unlock()
}

func (d *hookTestDesktop) Input(_ context.Context, _ App, _ Window, a Action) error {
	d.mu.Lock()
	d.inputs = append(d.inputs, a)
	cb := d.onInput
	d.mu.Unlock()
	if cb != nil {
		cb(a)
	}
	return nil
}

func (d *hookTestDesktop) ArmKillSwitch(onTrigger func()) (func(), bool) {
	d.mu.Lock()
	d.armCalls++
	d.triggerFn = onTrigger
	d.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			d.mu.Lock()
			d.disarmCalls++
			d.triggerFn = nil
			d.mu.Unlock()
		})
	}, true
}

func (d *hookTestDesktop) UserIdleDuration(context.Context) (time.Duration, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.idleDur, nil
}

func (d *hookTestDesktop) CursorPosition(context.Context) (float64, float64, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cursorX, d.cursorY, d.hasCursor
}

func newHookTestFixture(t *testing.T) (*Service, *hookTestDesktop, Scope) {
	t.Helper()
	d := &hookTestDesktop{
		app:     App{ID: "42:1", PID: 42, Name: "Fixture", BundleID: "test.fixture", Path: "/Applications/Fixture.app", Started: "1"},
		windows: []Window{{ID: "win-1", Title: "Main", Bounds: Rect{X: 100, Y: 50, Width: 600, Height: 400}}},
		elements: []Element{
			{ID: 1, Role: "AXTextField", Name: "Search", Value: "", Bounds: Rect{X: 120, Y: 80, Width: 200, Height: 28}},
		},
		image:   "frame-v1",
		idleDur: 5 * time.Second,
	}
	s := newService(d)
	s.userIdleThreshold = 100 * time.Millisecond
	s.userYieldTimeout = 120 * time.Millisecond
	s.userIdlePollInterval = 15 * time.Millisecond
	s.postInputDelay = 0
	s.stepDelay = 0
	return s, d, Scope{SessionID: "ses_hook", Directory: "/repo"}
}

type revokedDuringInspect struct {
	*hookTestDesktop
	revoke func()
	active bool
}

func (d *revokedDuringInspect) Inspect(ctx context.Context, app App, window string, image bool) (Snapshot, error) {
	d.revoke()
	d.active = true
	return d.hookTestDesktop.Inspect(ctx, app, window, image)
}

func (d *revokedDuringInspect) ReleaseCaptureCache(string) { d.active = false }

func TestRevokeDuringInspectDiscardsLateCapture(t *testing.T) {
	_, desktop, scope := newHookTestFixture(t)
	d := &revokedDuringInspect{hookTestDesktop: desktop}
	s := newService(d)
	d.revoke = func() { s.Revoke(scope) }
	if _, err := s.Authorize(context.Background(), scope, d.app.ID); err != nil {
		t.Fatal(err)
	}
	snap, err := s.Observe(context.Background(), scope, "", true)
	if err == nil || snap.Image != "" || d.active {
		t.Fatalf("late image after revoke: active=%v image=%q err=%v", d.active, snap.Image, err)
	}
}

func TestKillSwitchLifecycleAndEmergencyStopOrder(t *testing.T) {
	s, d, scope := newHookTestFixture(t)
	var events []string
	var mu sync.Mutex
	s.SetStateObserver(func(grants []Grant) {
		mu.Lock()
		if len(grants) == 0 {
			events = append(events, "state:empty")
		} else if grants[0].Paused {
			events = append(events, "state:paused")
		} else {
			events = append(events, "state:active")
		}
		mu.Unlock()
	})
	s.SetEmergencyStopObserver(func() {
		mu.Lock()
		events = append(events, "emergency")
		mu.Unlock()
	})

	grant, err := s.Authorize(context.Background(), scope, d.app.ID)
	if err != nil {
		t.Fatalf("Authorize failed: %v", err)
	}
	if !grant.KillSwitchArmed || !s.KillSwitchArmed() {
		t.Fatalf("expected kill switch armed on authorize")
	}
	if perms, err := s.Permissions(context.Background(), ""); err != nil || !perms.KillSwitchArmed {
		t.Fatalf("expected Permissions.KillSwitchArmed=true, got %+v err=%v", perms, err)
	}

	// Pausing must disarm the kill switch and release any warm capture cache.
	s.Pause(scope, true)
	if s.KillSwitchArmed() || d.disarmCalls != 1 || len(d.releaseCalls) != 1 {
		t.Fatalf("expected disarm+release on pause: armed=%v disarms=%d releases=%v", s.KillSwitchArmed(), d.disarmCalls, d.releaseCalls)
	}

	// Resuming re-arms the kill switch.
	s.Pause(scope, false)
	if !s.KillSwitchArmed() || d.armCalls != 2 {
		t.Fatalf("expected re-arm on resume: armed=%v arms=%d", s.KillSwitchArmed(), d.armCalls)
	}

	// Triggering emergency stop must revoke grants, disarm, emit emergency callback BEFORE empty-state observer.
	mu.Lock()
	events = nil
	mu.Unlock()
	d.mu.Lock()
	trigger := d.triggerFn
	d.mu.Unlock()
	if trigger == nil {
		t.Fatal("expected active kill switch trigger callback")
	}
	trigger()

	if s.Current(scope) != nil || s.KillSwitchArmed() || d.disarmCalls != 2 {
		t.Fatalf("expected clean emergency stop: grant=%+v armed=%v disarms=%d", s.Current(scope), s.KillSwitchArmed(), d.disarmCalls)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(events) != 2 || events[0] != "emergency" || events[1] != "state:empty" {
		t.Fatalf("expected emergency observer before empty state to prevent HUD flicker, got %v", events)
	}
}

func TestPhysicalCursorTakeoverDefersAndAbortsMidSequence(t *testing.T) {
	s, d, scope := newHookTestFixture(t)
	if _, err := s.Authorize(context.Background(), scope, d.app.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.SetExecutionMode(scope, ExecutionModeForeground); err != nil {
		t.Fatal(err)
	}

	// 1. Initial click succeeds and records synthetic cursor at (100+40, 50+40) = (140, 90).
	snap, err := s.Observe(context.Background(), scope, "", false)
	if err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	d.hasCursor = true
	d.cursorX, d.cursorY = 140, 90
	d.mu.Unlock()
	receipt, err := s.ExecuteAndObserve(context.Background(), scope, Action{
		Action:        "click",
		ObservationID: snap.ObservationID,
		WindowID:      "win-1",
		X:             40,
		Y:             40,
		PointProvided: true,
	}, false, false)
	if err != nil || receipt.DispatchTier != DispatchTierForeground {
		t.Fatalf("expected first foreground click to succeed: receipt=%+v err=%v", receipt, err)
	}

	// 2. Immediately after Hoxi's click (within syntheticInputSlack), human yanks mouse > 64px away.
	// waitForUserIdle must treat that as real human activity and defer cleanly with zero extra input.
	d.mu.Lock()
	d.idleDur = 5 * time.Millisecond
	d.cursorX, d.cursorY = 500, 350
	beforeCount := len(d.inputs)
	d.mu.Unlock()
	_, err = s.ExecuteAndObserve(context.Background(), scope, Action{
		Action:        "click",
		ObservationID: receipt.Snapshot.ObservationID,
		WindowID:      "win-1",
		X:             40,
		Y:             40,
		PointProvided: true,
	}, false, false)
	if !errors.Is(err, ErrUserActiveDeferred) {
		t.Fatalf("expected ErrUserActiveDeferred on immediate physical mouse takeover, got %v", err)
	}
	if len(d.inputs) != beforeCount {
		t.Fatalf("expected zero inputs dispatched after takeover deferral, got %d->%d", beforeCount, len(d.inputs))
	}

	// 3. During multi-step foreground type(clear=true), if human grabs mouse right after focus click,
	// sendInput must abort before SelectAll/Backspace/typing.
	d.mu.Lock()
	d.idleDur = 5 * time.Second
	d.cursorX, d.cursorY = 220, 94
	d.inputs = nil
	d.onInput = func(a Action) {
		if a.Action == "click" {
			d.mu.Lock()
			d.cursorX, d.cursorY = 640, 420
			d.mu.Unlock()
		}
	}
	d.mu.Unlock()

	snap2, err := s.Observe(context.Background(), scope, "", false)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.ExecuteAndObserve(context.Background(), scope, Action{
		Action:        "type",
		ObservationID: snap2.ObservationID,
		WindowID:      "win-1",
		X:             120,
		Y:             44,
		PointProvided: true,
		Text:          "hello",
		Clear:         true,
		Key:           "Enter",
	}, false, false)
	if !errors.Is(err, ErrUserActiveDeferred) {
		t.Fatalf("expected ErrUserActiveDeferred mid-sequence after mouse grab, got %v", err)
	}
	d.mu.Lock()
	gotInputs := append([]Action(nil), d.inputs...)
	d.mu.Unlock()
	if len(gotInputs) != 1 || gotInputs[0].Action != "click" {
		t.Fatalf("expected abort right after initial click before clear/type, got %+v", gotInputs)
	}

	// 4. After user later becomes idle elsewhere on screen, a non-pointing key/type action must NOT
	// falsely abort against an old click coordinate from an earlier action.
	d.mu.Lock()
	d.idleDur = 5 * time.Second
	d.cursorX, d.cursorY = 920, 610
	d.inputs = nil
	d.onInput = nil
	d.mu.Unlock()
	snap3, err := s.Observe(context.Background(), scope, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ExecuteAndObserve(context.Background(), scope, Action{
		Action:        "key",
		ObservationID: snap3.ObservationID,
		WindowID:      "win-1",
		Key:           "Enter",
	}, false, false); err != nil {
		t.Fatalf("expected non-pointing key action to succeed once user is idle elsewhere, got %v", err)
	}
}

func TestFreshCaptureCacheActionFeedbackAndChangedSignal(t *testing.T) {
	s, d, scope := newHookTestFixture(t)
	if _, err := s.Authorize(context.Background(), scope, d.app.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.SetExecutionMode(scope, ExecutionModeForeground); err != nil {
		t.Fatal(err)
	}

	var feedback []ActionFeedback
	var inputSeenAfterHide bool
	s.SetActionFeedbackObserver(func(ev ActionFeedback) {
		feedback = append(feedback, ev)
	})
	d.onInput = func(Action) {
		inputSeenAfterHide = len(feedback) == 1 && feedback[0].Phase == ActionFeedbackBeforeForeground
	}

	// 1. No-op click (neither AX nor image changes) -> Changed == false, InspectFresh receives freshAfter.
	snap, err := s.Observe(context.Background(), scope, "", true)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := s.ExecuteAndObserve(context.Background(), scope, Action{
		Action:        "click",
		ObservationID: snap.ObservationID,
		WindowID:      "win-1",
		ElementID:     1,
	}, true, false)
	if err != nil {
		t.Fatalf("ExecuteAndObserve failed: %v", err)
	}
	if !inputSeenAfterHide {
		t.Fatalf("expected ActionFeedbackBeforeForeground synchronously before foreground Input")
	}
	if len(feedback) != 2 || feedback[1].Phase != ActionFeedbackDispatched || !feedback[1].HasTarget {
		t.Fatalf("expected before_foreground + dispatched feedback, got %+v", feedback)
	}
	if len(d.freshAfters) != 1 || d.freshAfters[0].IsZero() {
		t.Fatalf("expected InspectFresh called with non-zero freshAfter, got %v", d.freshAfters)
	}
	if receipt.Changed == nil || *receipt.Changed {
		t.Fatalf("expected Changed=false when UI and image are identical, got %v", receipt.Changed)
	}

	// 2. Canvas app (zero AX elements) where screenshot changes -> Changed == true.
	d.mu.Lock()
	d.elements = nil
	d.image = "canvas-before"
	d.onInput = func(Action) {
		d.mu.Lock()
		d.image = "canvas-after"
		d.mu.Unlock()
	}
	d.mu.Unlock()

	snap2, err := s.Observe(context.Background(), scope, "", true)
	if err != nil {
		t.Fatal(err)
	}
	receipt2, err := s.ExecuteAndObserve(context.Background(), scope, Action{
		Action:        "click",
		ObservationID: snap2.ObservationID,
		WindowID:      "win-1",
		X:             30,
		Y:             30,
		PointProvided: true,
	}, true, false)
	if err != nil {
		t.Fatalf("second ExecuteAndObserve failed: %v", err)
	}
	if receipt2.Changed == nil || !*receipt2.Changed {
		t.Fatalf("expected Changed=true when canvas screenshot changed, got %v", receipt2.Changed)
	}
}
