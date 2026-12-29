package computer

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeDesktop struct {
	mu          sync.Mutex
	app         App
	resized     bool
	inputs      int
	lastActions []Action
	entered     chan struct{}
	wait        bool
	secure      bool
	inspect     func(context.Context, Snapshot, string, bool) (Snapshot, error)
}

func (f *fakeDesktop) Permissions(context.Context, string) (Permissions, error) {
	return Permissions{Supported: true, Accessibility: true, ScreenRecording: true}, nil
}
func (f *fakeDesktop) Apps(context.Context) ([]App, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return []App{f.app}, nil
}
func (f *fakeDesktop) Inspect(ctx context.Context, _ App, window string, image bool) (Snapshot, error) {
	f.mu.Lock()
	width := float64(800)
	if f.resized {
		width = 600
	}
	img := ""
	if image {
		img = "jpeg-data"
	}
	snapshot := Snapshot{
		WindowID: "one",
		Windows:  []Window{{ID: "one", Bounds: Rect{X: 100, Y: 50, Width: width, Height: 600}}},
		Elements: []Element{
			{ID: 1, Role: "AXTextField", Name: "private", Value: "password", Bounds: Rect{X: 140, Y: 90, Width: 200, Height: 30}, Secure: f.secure, Focused: f.inputs > 0},
			{ID: 2, Role: "AXButton", Name: "Submit", NativeID: "submit", Bounds: Rect{X: 200, Y: 150, Width: 100, Height: 40}},
		},
		ElementsComplete: true,
		Image:            img,
		Width:            int(width),
		Height:           600,
	}
	inspect := f.inspect
	f.mu.Unlock()
	if inspect != nil {
		return inspect(ctx, snapshot, window, image)
	}
	return snapshot, nil
}
func (f *fakeDesktop) Input(ctx context.Context, _ App, _ Window, a Action) error {
	f.mu.Lock()
	f.inputs++
	f.lastActions = append(f.lastActions, a)
	wait := f.wait
	entered := f.entered
	f.mu.Unlock()
	if entered != nil {
		close(entered)
	}
	if wait {
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}
func desktopFixture(t *testing.T) (*Service, *fakeDesktop, Scope) {
	t.Helper()
	fake := &fakeDesktop{app: App{ID: "target", PID: 1234, Name: "Fixture", BundleID: "test.fixture", Started: "one", Path: "/fixture"}}
	service := newService(fake)
	scope := Scope{SessionID: "ses_one", Directory: "/repo"}
	if _, err := service.Authorize(context.Background(), scope, "target"); err != nil {
		t.Fatal(err)
	}
	return service, fake, scope
}
func observeAction(t *testing.T, s *Service, scope Scope) Action {
	t.Helper()
	state, err := s.Observe(context.Background(), scope, "", true)
	if err != nil {
		t.Fatal(err)
	}
	return Action{Action: "click", ObservationID: state.ObservationID, WindowID: "one", X: 10, Y: 20}
}
func TestDesktopGrantOwnershipAndReplay(t *testing.T) {
	s, f, scope := desktopFixture(t)
	action := observeAction(t, s, scope)
	if _, err := s.Authorize(context.Background(), Scope{SessionID: "ses_other", Directory: "/repo"}, "target"); err == nil {
		t.Fatal("app shared by concurrent sessions")
	}
	if err := s.Execute(context.Background(), Scope{SessionID: "ses_other", Directory: "/repo"}, action); err == nil {
		t.Fatal("cross-session action accepted")
	}
	if _, err := s.Observe(context.Background(), scope, "", false); err != nil {
		t.Fatal(err)
	} // UI polling must not invalidate the model's observation.
	if err := s.Execute(context.Background(), scope, action); err != nil {
		t.Fatal(err)
	}
	if err := s.Execute(context.Background(), scope, action); err == nil {
		t.Fatal("input replay accepted")
	}
	if f.inputs != 1 {
		t.Fatal("unexpected input count", f.inputs)
	}
}
func TestDesktopRevocationPauseResizeAndProcessReuse(t *testing.T) {
	for _, change := range []string{"revoke", "pause", "resize", "process", "path", "expired"} {
		t.Run(change, func(t *testing.T) {
			s, f, scope := desktopFixture(t)
			action := observeAction(t, s, scope)
			switch change {
			case "revoke":
				s.Revoke(scope)
			case "pause":
				s.Pause(scope, true)
			case "resize":
				f.resized = true
			case "process":
				f.app.Started = "two"
			case "path":
				f.app.Path = "/different"
			case "expired":
				s.now = func() time.Time { return time.Now().Add(6 * time.Minute) }
			}
			if err := s.Execute(context.Background(), scope, action); err == nil {
				t.Fatal("stale input accepted")
			}
			if f.inputs != 0 {
				t.Fatal("unsafe native input executed")
			}
		})
	}
}
func TestDesktopSecureValuesAndBounds(t *testing.T) {
	s, f, scope := desktopFixture(t)
	f.secure = true
	snapshot, err := s.Observe(context.Background(), scope, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Elements[0].Value != "" || snapshot.Elements[0].Name != "" {
		t.Fatal("password accessibility value leaked")
	}
	action := observeAction(t, s, scope)
	action.X = 800
	if s.Execute(context.Background(), scope, action) == nil {
		t.Fatal("off-window coordinates accepted")
	}
	if f.inputs != 0 {
		t.Fatal("out-of-bounds input dispatched")
	}
	for _, app := range []App{{Name: "Hoxi"}, {BundleID: "ai.hoxi.desktop"}, {BundleID: "com.apple.systempreferences"}, {Path: `C:\\Windows\\System32\\consent.exe`, BundleID: "com.apple.securityagent"}} {
		if !BlockedApp(app) {
			t.Fatal("protected app allowed", app)
		}
	}
}
func TestDesktopEmergencyStopCancelsInFlightInput(t *testing.T) {
	s, f, scope := desktopFixture(t)
	f.wait = true
	f.entered = make(chan struct{})
	action := observeAction(t, s, scope)
	done := make(chan error, 1)
	go func() { done <- s.Execute(context.Background(), scope, action) }()
	<-f.entered
	s.Stop()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("emergency stop did not cancel input")
	}
	if s.Current(scope) != nil {
		t.Fatal("stop kept app grants")
	}
}

type delayedDesktop struct {
	*fakeDesktop
	permission func()
	inspection func()
}

func (f *delayedDesktop) Permissions(ctx context.Context, prompt string) (Permissions, error) {
	if f.permission != nil {
		f.permission()
	}
	return f.fakeDesktop.Permissions(ctx, prompt)
}
func (f *delayedDesktop) Inspect(ctx context.Context, app App, window string, image bool) (Snapshot, error) {
	if f.inspection != nil {
		f.inspection()
	}
	return f.fakeDesktop.Inspect(ctx, app, window, image)
}

func TestDesktopStopDuringConfirmationCannotRegrantApp(t *testing.T) {
	s, f, scope := desktopFixture(t)
	version := s.AuthorizationVersion()
	s.backend = &delayedDesktop{fakeDesktop: f, permission: func() { s.Stop() }}
	if _, err := s.AuthorizeConfirmed(context.Background(), scope, "target", version); err == nil {
		t.Fatal("confirmation restored app access after emergency stop")
	}
	if s.Current(scope) != nil {
		t.Fatal("stopped grant restored")
	}
}

func TestDesktopPauseAndResumeDiscardInFlightObservation(t *testing.T) {
	s, f, scope := desktopFixture(t)
	s.backend = &delayedDesktop{fakeDesktop: f, inspection: func() { s.Pause(scope, true); s.Pause(scope, false) }}
	if _, err := s.Observe(context.Background(), scope, "", true); err == nil {
		t.Fatal("old capture survived a pause and resume")
	}
	if len(s.grants[scope].observations) != 0 {
		t.Fatal("stale observation stored")
	}
}
func TestDesktopInputValidationAndGlobalShortcuts(t *testing.T) {
	for _, key := range []string{"Meta+Tab", "Meta+Space", "Meta+Alt+Escape", "Alt+Tab", "Alt+F4", "Meta+F3", "Meta+F11", "Control+Alt+Delete", "Control+Escape", "Control+Control+a", "Bogus+a"} {
		if _, err := ParseKey(key); err == nil {
			t.Fatal("unsafe shortcut accepted", key)
		}
		if ValidateAction(Action{Action: "type", ObservationID: strings.Repeat("a", 32), WindowID: "one", Text: "hello", Key: key}) == nil {
			t.Fatal("unsafe shortcut accepted on compound type+key", key)
		}
	}
	for _, key := range []string{"Enter", "Control+a", "Meta+c", "Shift+ArrowLeft", "Alt+ArrowRight", "F1", "F5", "F12", "Shift+F10"} {
		if _, err := ParseKey(key); err != nil {
			t.Fatal(key, err)
		}
	}
	if ValidateAction(Action{Action: "type", ObservationID: strings.Repeat("a", 32), WindowID: "one", Text: strings.Repeat("a", 8193)}) == nil {
		t.Fatal("unbounded text accepted")
	}
	if ValidateAction(Action{Action: "execute", ObservationID: strings.Repeat("a", 32), WindowID: "one"}) == nil {
		t.Fatal("arbitrary desktop operation accepted")
	}
	if err := ValidateAction(Action{Action: "move", ObservationID: strings.Repeat("a", 32), WindowID: "one", X: 25, Y: 35}); err != nil {
		t.Fatal("move action rejected", err)
	}
}

func TestDesktopElementTargetingWindowBoundsAndLastAction(t *testing.T) {
	s, f, scope := desktopFixture(t)
	snapshot, err := s.Observe(context.Background(), scope, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Elements[1].WindowBounds == nil || snapshot.Elements[1].WindowBounds.X != 100 || snapshot.Elements[1].WindowBounds.Y != 100 {
		t.Fatalf("unexpected windowBounds: %+v", snapshot.Elements[1].WindowBounds)
	}
	// Click element 2 by elementID (center screen = (250, 170), window-relative = (150, 120))
	err = s.Execute(context.Background(), scope, Action{
		Action:        "click",
		ObservationID: snapshot.ObservationID,
		WindowID:      "one",
		ElementID:     2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.lastActions) != 1 || f.lastActions[0].X != 150 || f.lastActions[0].Y != 120 {
		t.Fatalf("expected window-relative center (150, 120), got %+v", f.lastActions)
	}
	grant := s.Current(scope)
	if grant == nil || grant.LastAction != "click" || grant.LastActionAt == 0 {
		t.Fatalf("expected LastAction=click on grant, got %+v", grant)
	}

	// Type into element 1 by elementID with compound Key="Enter": should click first, then type, then key Enter
	snapshot2, err := s.Observe(context.Background(), scope, "", false)
	if err != nil {
		t.Fatal(err)
	}
	err = s.Execute(context.Background(), scope, Action{
		Action:        "type",
		ObservationID: snapshot2.ObservationID,
		WindowID:      "one",
		ElementID:     1,
		Text:          "hello",
		Key:           "Enter",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.lastActions) != 4 || f.lastActions[1].Action != "click" || f.lastActions[2].Action != "type" || f.lastActions[2].Key != "" || f.lastActions[3].Action != "key" || f.lastActions[3].Key != "Enter" {
		t.Fatalf("expected click+type+key sequence, got %+v", f.lastActions)
	}

	// AutoApprove resets on Pause and cannot be enabled while paused
	s.SetAutoApprove(scope, true)
	if !s.Current(scope).AutoApprove {
		t.Fatal("expected AutoApprove=true on active grant")
	}
	s.Pause(scope, true)
	if s.Current(scope).AutoApprove {
		t.Fatal("expected Pause(true) to clear AutoApprove")
	}
	s.SetAutoApprove(scope, true)
	if s.Current(scope).AutoApprove {
		t.Fatal("expected SetAutoApprove on paused grant to be ignored")
	}
	if s.SetAutoApproveForApp(scope, "target", true) {
		t.Fatal("expected SetAutoApproveForApp on paused grant to return false")
	}
	s.Pause(scope, false)
	if s.SetAutoApproveForApp(scope, "other-app", true) || s.Current(scope).AutoApprove {
		t.Fatal("expected SetAutoApproveForApp with mismatched appID to be rejected")
	}
	if !s.SetAutoApproveForApp(scope, "target", true) || !s.Current(scope).AutoApprove {
		t.Fatal("expected SetAutoApproveForApp with matching appID to succeed")
	}
	s.SetAutoApprove(scope, false)
	ver := s.AuthorizationVersion()
	granted, err := s.AuthorizeConfirmedWithAutoApprove(context.Background(), scope, "target", ver, true)
	if err != nil || !granted.AutoApprove || !s.Current(scope).AutoApprove {
		t.Fatalf("expected AuthorizeConfirmedWithAutoApprove to atomically set AutoApprove=true, got %+v err=%v", granted, err)
	}
	s.SetAutoApprove(scope, false)

	// Secure element should reject elementID targeting
	f.secure = true
	snapshot3, err := s.Observe(context.Background(), scope, "", false)
	if err != nil {
		t.Fatal(err)
	}
	err = s.Execute(context.Background(), scope, Action{
		Action:        "click",
		ObservationID: snapshot3.ObservationID,
		WindowID:      "one",
		ElementID:     1,
	})
	if err == nil || err.Error() != "secure_field_requires_manual_input" {
		t.Fatalf("expected secure_field_requires_manual_input, got %v", err)
	}
}

func TestDesktopForgetSessionReleasesAppOwnershipAndGrantSlots(t *testing.T) {
	s, _, scope := desktopFixture(t)
	otherScope := Scope{SessionID: "ses_two", Directory: "/repo"}
	if _, err := s.Authorize(context.Background(), otherScope, "target"); err == nil {
		t.Fatal("expected app_owned_by_another_session before ForgetSession")
	}
	s.ForgetSession(scope.SessionID)
	if s.Current(scope) != nil {
		t.Fatal("expected grant for forgotten session to be cleared")
	}
	if _, err := s.Authorize(context.Background(), otherScope, "target"); err != nil {
		t.Fatalf("expected another session to authorize target app after ForgetSession, got %v", err)
	}
}

func TestDesktopWaitClearAndCancelPaths(t *testing.T) {
	s, f, scope := desktopFixture(t)

	// Invalid wait durations must be rejected.
	for _, bad := range []time.Duration{0, -time.Second, MaxWaitDuration + time.Second} {
		if _, err := s.Wait(context.Background(), scope, "", bad, false, nil); err == nil || err.Error() != "invalid_wait_seconds" {
			t.Fatalf("expected invalid_wait_seconds for %v, got %v", bad, err)
		}
	}

	// Normal short wait returns a fresh observation with waitedMs and optional image.
	snap, err := s.Wait(context.Background(), scope, "", 15*time.Millisecond, true, nil)
	if err != nil {
		t.Fatalf("Wait failed: %v", err)
	}
	if snap.ObservationID == "" || snap.Image != "jpeg-data" || snap.WaitedMs < 1 {
		t.Fatalf("unexpected Wait snapshot: %+v", snap)
	}

	// Pause immediately cancels an in-flight Wait.
	waitDone := make(chan error, 1)
	go func() {
		_, wErr := s.Wait(context.Background(), scope, "", 5*time.Second, false, nil)
		waitDone <- wErr
	}()
	time.Sleep(15 * time.Millisecond)
	s.Pause(scope, true)
	select {
	case wErr := <-waitDone:
		if wErr == nil || wErr.Error() != "app_permission_changed" {
			t.Fatalf("expected app_permission_changed on Pause during Wait, got %v", wErr)
		}
	case <-time.After(time.Second):
		t.Fatal("Pause did not wake up Wait promptly")
	}
	s.Pause(scope, false)

	// Clear=true on non-type action must be rejected.
	if err := ValidateAction(Action{Action: "click", ObservationID: strings.Repeat("a", 32), WindowID: "one", Clear: true}); err == nil {
		t.Fatal("expected Clear=true on click to be rejected")
	}

	// Clear=true on type sends click -> selectAll -> Backspace -> type -> key.
	snap2, err := s.Observe(context.Background(), scope, "", false)
	if err != nil {
		t.Fatal(err)
	}
	f.lastActions = nil
	err = s.Execute(context.Background(), scope, Action{
		Action:        "type",
		ObservationID: snap2.ObservationID,
		WindowID:      "one",
		ElementID:     1,
		Text:          "next prompt",
		Clear:         true,
		Key:           "Enter",
	})
	if err != nil {
		t.Fatalf("type with Clear=true failed: %v", err)
	}
	if len(f.lastActions) != 5 ||
		f.lastActions[0].Action != "click" ||
		f.lastActions[1].Action != "key" || f.lastActions[1].Key != selectAllChord() ||
		f.lastActions[2].Action != "key" || f.lastActions[2].Key != "Backspace" ||
		f.lastActions[3].Action != "type" || f.lastActions[3].Clear ||
		f.lastActions[4].Action != "key" || f.lastActions[4].Key != "Enter" {
		t.Fatalf("unexpected clear+type+key sequence: %+v", f.lastActions)
	}

	// Stop cancels in-flight Wait immediately too.
	waitDone2 := make(chan error, 1)
	go func() {
		_, wErr := s.Wait(context.Background(), scope, "", 5*time.Second, false, nil)
		waitDone2 <- wErr
	}()
	time.Sleep(15 * time.Millisecond)
	s.Stop()
	select {
	case wErr := <-waitDone2:
		if wErr == nil {
			t.Fatal("expected Wait error after Stop")
		}
	case <-time.After(time.Second):
		t.Fatal("Stop did not wake up Wait promptly")
	}
}

type badgeFakeDesktop struct {
	*fakeDesktop
	extraApps []App
	liveBadge string
}

func (b *badgeFakeDesktop) Apps(ctx context.Context) ([]App, error) {
	base, err := b.fakeDesktop.Apps(ctx)
	if err != nil {
		return nil, err
	}
	return append(base, b.extraApps...), nil
}

func (b *badgeFakeDesktop) AppBadge(_ context.Context, _ App) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.liveBadge
}

func TestDesktopAppBadgesRespectBlockedAppsAndLiveStatus(t *testing.T) {
	fake := &fakeDesktop{
		app: App{
			ID: "chat:1", PID: 42, Name: "WeChat", BundleID: "com.tencent.xinWeChat",
			Path: "/Applications/WeChat.app/Contents/MacOS/WeChat", Started: "1", Badge: "  3  ",
		},
	}
	backend := &badgeFakeDesktop{
		fakeDesktop: fake,
		extraApps: []App{
			{
				ID: "term:2", PID: 43, Name: "Terminal", BundleID: "com.apple.Terminal",
				Path: "/System/Applications/Utilities/Terminal.app/Contents/MacOS/Terminal", Started: "1", Badge: "9",
			},
			{
				ID: "long:3", PID: 44, Name: "Notes", BundleID: "com.apple.Notes",
				Path: "/System/Applications/Notes.app/Contents/MacOS/Notes", Started: "1", Badge: strings.Repeat("x", 40),
			},
		},
		liveBadge: "5",
	}
	s := newService(backend)
	apps, err := s.Apps(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(apps) != 3 {
		t.Fatalf("expected 3 apps, got %d", len(apps))
	}
	if apps[0].Blocked || apps[0].Badge != "3" {
		t.Fatalf("expected trimmed badge '3' on allowed app, got %+v", apps[0])
	}
	if !apps[1].Blocked || apps[1].Badge != "" {
		t.Fatalf("blocked app must strip badge, got %+v", apps[1])
	}
	if len([]rune(apps[2].Badge)) != 32 {
		t.Fatalf("expected badge capped to 32 runes, got len=%d (%q)", len([]rune(apps[2].Badge)), apps[2].Badge)
	}

	scope := Scope{SessionID: "ses_badge", Directory: "/repo"}
	if _, err := s.Authorize(context.Background(), scope, "chat:1"); err != nil {
		t.Fatal(err)
	}
	cur := s.CurrentWithBadge(context.Background(), scope)
	if cur == nil || cur.App.Badge != "5" {
		t.Fatalf("expected live badge '5' from CurrentWithBadge, got %+v", cur)
	}
	backend.mu.Lock()
	backend.liveBadge = "  "
	backend.mu.Unlock()
	cur2 := s.CurrentWithBadge(context.Background(), scope)
	if cur2 == nil || cur2.App.Badge != "" {
		t.Fatalf("expected cleared badge '', got %+v", cur2)
	}
}
