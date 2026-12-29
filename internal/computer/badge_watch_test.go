package computer

import (
	"context"
	"sync"
	"testing"
	"time"
)

type dynamicBadgeBackend struct {
	mu       sync.Mutex
	apps     []App
	snapshot Snapshot
	badges   map[int]string
}

func (b *dynamicBadgeBackend) Permissions(context.Context, string) (Permissions, error) {
	return Permissions{Supported: true, Accessibility: true, ScreenRecording: true}, nil
}

func (b *dynamicBadgeBackend) Inspect(context.Context, App, string, bool) (Snapshot, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.snapshot, nil
}

func (b *dynamicBadgeBackend) Input(context.Context, App, Window, Action) error { return nil }

func (b *dynamicBadgeBackend) Apps(ctx context.Context) ([]App, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]App, len(b.apps))
	copy(out, b.apps)
	for i := range out {
		out[i].Badge = b.badges[out[i].PID]
	}
	return out, nil
}

func (b *dynamicBadgeBackend) AppBadge(_ context.Context, app App) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.badges[app.PID]
}

func (b *dynamicBadgeBackend) setBadge(pid int, badge string) {
	b.mu.Lock()
	b.badges[pid] = badge
	b.mu.Unlock()
}

func TestWaitBadgeChangedZeroScreenshot(t *testing.T) {
	app := App{ID: "200:1", PID: 200, Name: "WeChat", BundleID: "com.tencent.xinWeChat", Path: "/Applications/WeChat.app/Contents/MacOS/WeChat", Started: "1"}
	win := Window{ID: "w1", Title: "WeChat", Bounds: Rect{X: 0, Y: 0, Width: 800, Height: 600}}
	be := &dynamicBadgeBackend{
		apps:     []App{app},
		snapshot: Snapshot{App: app, Windows: []Window{win}, WindowID: "w1", ElementsComplete: true},
		badges:   map[int]string{200: "1"},
	}
	svc := NewWithBackend(be)
	svc.badgePollInterval = 15 * time.Millisecond
	scope := Scope{SessionID: "ses_badge_wait", Directory: t.TempDir()}
	if _, err := svc.Authorize(context.Background(), scope, app.ID); err != nil {
		t.Fatal(err)
	}

	// Simulate incoming WeChat message incrementing Dock badge from "1" -> "2".
	go func() {
		time.Sleep(40 * time.Millisecond)
		be.setBadge(200, "2")
	}()

	res, err := svc.WaitWithOptions(
		context.Background(), scope, "", 2*time.Second,
		ObserveOptions{Image: false},
		&WaitCondition{Kind: "badge_changed"},
	)
	if err != nil {
		t.Fatalf("Wait badge_changed failed: %v", err)
	}
	if res.ConditionStatus != "matched" || res.PreviousBadge != "1" || res.Badge != "2" {
		t.Fatalf("unexpected WaitResult: %+v", res)
	}
	if res.Snapshot != nil {
		t.Fatalf("expected zero-screenshot wait to return nil Snapshot, got %+v", res.Snapshot)
	}
}

func TestWaitBadgeChangedTimeoutReturnsLatestBadge(t *testing.T) {
	app := App{ID: "201:1", PID: 201, Name: "WeChat", BundleID: "com.tencent.xinWeChat", Path: "/Applications/WeChat.app/Contents/MacOS/WeChat", Started: "1"}
	win := Window{ID: "w1", Title: "WeChat", Bounds: Rect{X: 0, Y: 0, Width: 800, Height: 600}}
	be := &dynamicBadgeBackend{
		apps:     []App{app},
		snapshot: Snapshot{App: app, Windows: []Window{win}, WindowID: "w1", ElementsComplete: true},
		badges:   map[int]string{201: "1"},
	}
	svc := NewWithBackend(be)
	svc.badgePollInterval = 15 * time.Millisecond
	scope := Scope{SessionID: "ses_badge_timeout", Directory: t.TempDir()}
	if _, err := svc.Authorize(context.Background(), scope, app.ID); err != nil {
		t.Fatal(err)
	}

	// Change badge from "1" -> "3" while waiting specifically for "5", then let it time out.
	go func() {
		time.Sleep(35 * time.Millisecond)
		be.setBadge(201, "3")
	}()

	res, err := svc.WaitWithOptions(
		context.Background(), scope, "", 160*time.Millisecond,
		ObserveOptions{Image: false},
		&WaitCondition{Kind: "badge_changed", Name: "5"},
	)
	if err != nil {
		t.Fatalf("Wait badge_changed failed: %v", err)
	}
	if res.ConditionStatus != "timed_out" || res.PreviousBadge != "1" || res.Badge != "3" {
		t.Fatalf("expected timed_out with PreviousBadge=\"1\" Badge=\"3\", got %+v", res)
	}
}

func TestWatchBadgesEmitsChangesAndExcludesBlockedApps(t *testing.T) {
	wechat := App{ID: "301:1", PID: 301, Name: "WeChat", BundleID: "com.tencent.xinWeChat", Path: "/Applications/WeChat.app/Contents/MacOS/WeChat", Started: "1"}
	terminal := App{ID: "302:1", PID: 302, Name: "Terminal", BundleID: "com.apple.Terminal", Path: "/System/Applications/Utilities/Terminal.app/Contents/MacOS/Terminal", Started: "1"}
	be := &dynamicBadgeBackend{
		apps:   []App{wechat, terminal},
		badges: map[int]string{301: "", 302: "9"},
	}
	svc := NewWithBackend(be)
	svc.badgePollInterval = 15 * time.Millisecond

	// Initial snapshot excludes blocked Terminal even though it has badge "9".
	initial, err := svc.Badges(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(initial) != 0 {
		t.Fatalf("expected blocked Terminal badge to be excluded, got %+v", initial)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events, err := svc.WatchBadges(ctx, "WeChat", 15*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}

	be.setBadge(301, "3")
	select {
	case ev := <-events:
		if ev.Name != "WeChat" || ev.PreviousBadge != "" || ev.Badge != "3" {
			t.Fatalf("unexpected first badge event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for WeChat badge increment event")
	}

	// Clearing badge emits a cleared event too.
	be.setBadge(301, "")
	select {
	case ev := <-events:
		if ev.PreviousBadge != "3" || ev.Badge != "" {
			t.Fatalf("unexpected clear badge event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for WeChat badge clear event")
	}

	cancel()
	select {
	case _, ok := <-events:
		if ok {
			t.Fatal("expected watch channel to close after cancel")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("watch channel did not close on cancel")
	}
}
