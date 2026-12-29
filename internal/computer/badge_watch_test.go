package computer

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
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

func TestWatchBadgesMatchesLocalizedAppViaBundleStem(t *testing.T) {
	// On zh-CN macOS, WeChat reports Name="微信" while Path ends with WeChat.app/...
	wechat := App{
		ID:       "310:1",
		PID:      310,
		Name:     "微信",
		BundleID: "com.tencent.xinWeChat",
		Path:     "/Applications/WeChat.app/Contents/MacOS/WeChat",
		Started:  "1",
	}
	be := &dynamicBadgeBackend{
		apps:   []App{wechat},
		badges: map[int]string{310: "2"},
	}
	svc := NewWithBackend(be)
	svc.badgePollInterval = 15 * time.Millisecond

	badges, err := svc.Badges(context.Background(), "WeChat")
	if err != nil {
		t.Fatal(err)
	}
	if len(badges) != 1 || badges[0].Name != "微信" || badges[0].Badge != "2" {
		t.Fatalf("expected filter 'WeChat' to match localized '微信' via bundle stem, got %+v", badges)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events, err := svc.WatchBadges(ctx, "WeChat", 15*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	be.setBadge(310, "4")
	select {
	case ev := <-events:
		if ev.Name != "微信" || ev.PreviousBadge != "2" || ev.Badge != "4" {
			t.Fatalf("unexpected localized badge event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for localized WeChat badge event")
	}
}

func TestWaitBadgeForAppWithoutGrantAndRejectsBlocked(t *testing.T) {
	wechat := App{ID: "320:1", PID: 320, Name: "微信", BundleID: "com.tencent.xinWeChat", Path: "/Applications/WeChat.app/Contents/MacOS/WeChat", Started: "1"}
	term := App{ID: "321:1", PID: 321, Name: "Terminal", BundleID: "com.apple.Terminal", Path: "/System/Applications/Utilities/Terminal.app/Contents/MacOS/Terminal", Started: "1"}
	be := &dynamicBadgeBackend{
		apps:   []App{wechat, term},
		badges: map[int]string{320: "1", 321: "9"},
	}
	svc := NewWithBackend(be)
	svc.badgePollInterval = 15 * time.Millisecond

	// Blocked app must fail closed without watching.
	if _, err := svc.WaitBadgeForApp(context.Background(), term, 100*time.Millisecond, &WaitCondition{Kind: "badge_changed"}); err == nil {
		t.Fatal("expected blocked Terminal to fail WaitBadgeForApp")
	}

	// Non-blocked app succeeds WITHOUT any session grant or screenshot.
	go func() {
		time.Sleep(40 * time.Millisecond)
		be.setBadge(320, "2")
	}()
	res, err := svc.WaitBadgeForApp(context.Background(), wechat, 2*time.Second, &WaitCondition{Kind: "badge_changed"})
	if err != nil {
		t.Fatalf("WaitBadgeForApp failed: %v", err)
	}
	if res.ConditionStatus != "matched" || res.PreviousBadge != "1" || res.Badge != "2" || res.Snapshot != nil {
		t.Fatalf("unexpected WaitBadgeForApp result: %+v", res)
	}
}

type sparseAXOCRBackend struct {
	mu       sync.Mutex
	app      App
	win      Window
	imgB64   string
	ocrCalls int
	ocrTexts [][]OCRTextBox
}

func (b *sparseAXOCRBackend) Permissions(context.Context, string) (Permissions, error) {
	return Permissions{Supported: true, Accessibility: true, ScreenRecording: true}, nil
}
func (b *sparseAXOCRBackend) Apps(context.Context) ([]App, error)              { return []App{b.app}, nil }
func (b *sparseAXOCRBackend) Input(context.Context, App, Window, Action) error { return nil }
func (b *sparseAXOCRBackend) Inspect(_ context.Context, _ App, _ string, wantImage bool) (Snapshot, error) {
	r1 := Rect{X: 10, Y: 10, Width: 12, Height: 12}
	r2 := Rect{X: 30, Y: 10, Width: 12, Height: 12}
	r3 := Rect{X: 50, Y: 10, Width: 12, Height: 12}
	snap := Snapshot{
		App:      b.app,
		Windows:  []Window{b.win},
		WindowID: b.win.ID,
		// Sparse AX tree (like macOS WeChat 4.x: only 3 titlebar buttons, zero text elements).
		Elements: []Element{
			{ID: 1, WindowID: b.win.ID, Role: "AXButton", Bounds: r1, WindowBounds: &r1},
			{ID: 2, WindowID: b.win.ID, Role: "AXButton", Bounds: r2, WindowBounds: &r2},
			{ID: 3, WindowID: b.win.ID, Role: "AXButton", Bounds: r3, WindowBounds: &r3},
		},
		ElementsComplete: true,
		Width:            80,
		Height:           60,
	}
	if wantImage {
		snap.Image = b.imgB64
	}
	return snap, nil
}

func (b *sparseAXOCRBackend) RecognizeWindowText(_ context.Context, _ App, _ Window, _ string) ([]OCRTextBox, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	idx := b.ocrCalls
	b.ocrCalls++
	if idx >= len(b.ocrTexts) {
		idx = len(b.ocrTexts) - 1
	}
	if idx < 0 {
		return nil, nil
	}
	return b.ocrTexts[idx], nil
}

func makeTinyPNGBase64(t *testing.T) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 80, 60))
	for y := 0; y < 60; y++ {
		for x := 0; x < 80; x++ {
			img.Set(x, y, color.RGBA{R: 240, G: 240, B: 240, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestWaitTextConditionAutoUpgradesToOCRForSparseAX(t *testing.T) {
	app := App{ID: "400:1", PID: 400, Name: "微信", BundleID: "com.tencent.xinWeChat", Path: "/Applications/WeChat.app/Contents/MacOS/WeChat", Started: "1"}
	win := Window{ID: "w1", Title: "微信", Bounds: Rect{X: 0, Y: 0, Width: 800, Height: 600}}
	imgB64 := makeTinyPNGBase64(t)

	// 1. text_present finds OCR text on 2nd poll and strips Image when caller requested Image=false.
	bePresent := &sparseAXOCRBackend{
		app:    app,
		win:    win,
		imgB64: imgB64,
		ocrTexts: [][]OCRTextBox{
			{{Text: "搜索", Bounds: Rect{X: 20, Y: 20, Width: 60, Height: 20}, Confidence: 0.99}},
			{{Text: "可乐", Bounds: Rect{X: 20, Y: 80, Width: 60, Height: 20}, Confidence: 0.99}},
		},
	}
	svc1 := NewWithBackend(bePresent)
	scope1 := Scope{SessionID: "ses_ocr_present", Directory: t.TempDir()}
	if _, err := svc1.Authorize(context.Background(), scope1, app.ID); err != nil {
		t.Fatal(err)
	}
	res1, err := svc1.WaitWithOptions(
		context.Background(), scope1, "w1", 2*time.Second,
		ObserveOptions{Image: false},
		&WaitCondition{Kind: "text_present", Name: "可乐"},
	)
	if err != nil {
		t.Fatalf("Wait text_present failed: %v", err)
	}
	if res1.ConditionStatus != "matched" || res1.Snapshot == nil {
		t.Fatalf("expected OCR text_present match, got %+v", res1)
	}
	if res1.Snapshot.Image != "" {
		t.Fatalf("expected Image stripped when caller passed Image=false, got len=%d", len(res1.Snapshot.Image))
	}

	// 2. text_absent does NOT false-positive on sparse AX (must wait until OCR no longer sees the text).
	beAbsent := &sparseAXOCRBackend{
		app:    app,
		win:    win,
		imgB64: imgB64,
		ocrTexts: [][]OCRTextBox{
			{{Text: "发送中", Bounds: Rect{X: 20, Y: 80, Width: 60, Height: 20}, Confidence: 0.99}},
			{{Text: "已发送", Bounds: Rect{X: 20, Y: 80, Width: 60, Height: 20}, Confidence: 0.99}},
		},
	}
	svc2 := NewWithBackend(beAbsent)
	scope2 := Scope{SessionID: "ses_ocr_absent", Directory: t.TempDir()}
	if _, err := svc2.Authorize(context.Background(), scope2, app.ID); err != nil {
		t.Fatal(err)
	}
	res2, err := svc2.WaitWithOptions(
		context.Background(), scope2, "w1", 2*time.Second,
		ObserveOptions{Image: false},
		&WaitCondition{Kind: "text_absent", Name: "发送中"},
	)
	if err != nil {
		t.Fatalf("Wait text_absent failed: %v", err)
	}
	if res2.ConditionStatus != "matched" {
		t.Fatalf("expected OCR text_absent match after 2nd poll, got %+v", res2)
	}
	beAbsent.mu.Lock()
	calls := beAbsent.ocrCalls
	beAbsent.mu.Unlock()
	if calls < 2 {
		t.Fatalf("expected text_absent to consult OCR on at least 2 polls (not false-positive on sparse AX), got %d OCR calls", calls)
	}
}
