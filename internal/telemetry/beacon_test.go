package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/auth"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSendLaunchBeaconNeverUsesStoredAccount(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	store := auth.NewTokenStore()
	if err := store.SaveForServer("https://hoxi.ai", &auth.StoredAuth{
		DeviceToken: "prod-official-token",
		User:        auth.UserProfile{ID: 1, Email: "alice@hoxi.ai"},
	}); err != nil {
		t.Fatal(err)
	}

	var capturedAuth []string
	var capturedURLs []string
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			capturedURLs = append(capturedURLs, r.URL.String())
			capturedAuth = append(capturedAuth, r.Header.Get("Authorization"))
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
				Header:     make(http.Header),
			}, nil
		}),
	}

	for i, site := range []string{"https://hoxi.ai", "https://hoxi.work", "http://127.0.0.1:5400", "https://custom.example"} {
		sendLaunchBeacon(context.Background(), client, site, nil)
		if len(capturedAuth) != i+1 || capturedURLs[i] != site+"/api/hoxi/client-events" || capturedAuth[i] != "" {
			t.Fatalf("expected one anonymous launch event to %s", site)
		}
	}
}

func TestSendLaunchWithRetryRecoversAfterTransientFailure(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	t.Setenv("HOXI_DISABLE_TELEMETRY", "")
	t.Setenv("DO_NOT_TRACK", "")
	t.Setenv("HOXI_OFFLINE", "")
	prevDefault := defaultEnabled.Load()
	SetDefaultEnabled(true)
	defer SetDefaultEnabled(prevDefault)

	prevRetry := launchRetryDelay
	launchRetryDelay = 10 * time.Millisecond
	defer func() { launchRetryDelay = prevRetry }()

	var attempts atomic.Int32
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if attempts.Add(1) == 1 {
				return nil, errors.New("temporary network error")
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
				Header:     make(http.Header),
			}, nil
		}),
	}

	if ok := sendLaunchWithRetry(context.Background(), client, "https://hoxi.ai", nil); !ok {
		t.Fatal("expected launch retry to succeed on second attempt")
	}
	if got := attempts.Load(); got != 2 {
		t.Fatalf("attempts = %d, want 2", got)
	}
}

func TestRunLifecycleLoopSendsHeartbeatOnWallClockAdvanceAndStopsWhenDisabled(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	t.Setenv("HOXI_DISABLE_TELEMETRY", "")
	t.Setenv("DO_NOT_TRACK", "")
	t.Setenv("HOXI_OFFLINE", "")
	prevDefault := defaultEnabled.Load()
	SetDefaultEnabled(true)
	defer SetDefaultEnabled(prevDefault)

	prevRetry, prevInterval, prevTick, prevNow := launchRetryDelay, heartbeatInterval, heartbeatTick, nowFunc
	defer func() {
		launchRetryDelay = prevRetry
		heartbeatInterval = prevInterval
		heartbeatTick = prevTick
		nowFunc = prevNow
	}()

	var currentUnix atomic.Int64
	base := time.Date(2026, 12, 22, 6, 0, 0, 0, time.UTC)
	currentUnix.Store(base.Unix())
	nowFunc = func() time.Time { return time.Unix(currentUnix.Load(), 0).UTC() }
	launchRetryDelay = 5 * time.Millisecond
	heartbeatInterval = 10 * time.Minute
	heartbeatTick = 10 * time.Millisecond

	var (
		mu     sync.Mutex
		events []Event
	)
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.Header.Get("Authorization") != "" {
				t.Errorf("heartbeat must remain anonymous, got auth %q", r.Header.Get("Authorization"))
			}
			var evt Event
			if err := json.NewDecoder(r.Body).Decode(&evt); err != nil {
				t.Errorf("decode event: %v", err)
			}
			mu.Lock()
			events = append(events, evt)
			mu.Unlock()
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
				Header:     make(http.Header),
			}, nil
		}),
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		runLifecycleLoop(ctx, client, "https://hoxi.ai", nil)
		close(done)
	}()

	waitForCount := func(want int) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			n := len(events)
			mu.Unlock()
			if n >= want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		mu.Lock()
		defer mu.Unlock()
		t.Fatalf("timed out waiting for %d events, got %d (%+v)", want, len(events), events)
	}

	// 1. Initial install event sent immediately.
	waitForCount(1)
	mu.Lock()
	if events[0].Event != "install" || events[0].Package != "desktop" {
		mu.Unlock()
		t.Fatalf("first event = %+v, want install/desktop", events[0])
	}
	installID := events[0].InstallID
	mu.Unlock()

	// 2. Advancing wall clock by 5m (< 10m) must not trigger heartbeat.
	currentUnix.Store(base.Add(5 * time.Minute).Unix())
	time.Sleep(40 * time.Millisecond)
	mu.Lock()
	if len(events) != 1 {
		mu.Unlock()
		t.Fatalf("expected no heartbeat before 10m interval, got %d events", len(events))
	}
	mu.Unlock()

	// 3. Advancing wall clock by 11m (simulating active run or sleep/wake) triggers heartbeat.
	currentUnix.Store(base.Add(11 * time.Minute).Unix())
	waitForCount(2)
	mu.Lock()
	if events[1].Event != "heartbeat" || events[1].InstallID != installID {
		mu.Unlock()
		t.Fatalf("second event = %+v, want heartbeat with installId %q", events[1], installID)
	}
	mu.Unlock()

	// 4. Disabling telemetry at runtime stops subsequent heartbeats immediately.
	if err := SetEnabled(false); err != nil {
		t.Fatal(err)
	}
	currentUnix.Store(base.Add(25 * time.Minute).Unix())
	time.Sleep(40 * time.Millisecond)
	mu.Lock()
	if len(events) != 2 {
		mu.Unlock()
		t.Fatalf("expected no heartbeat after telemetry disabled, got %d events", len(events))
	}
	mu.Unlock()

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("lifecycle loop did not stop on context cancel")
	}
}
