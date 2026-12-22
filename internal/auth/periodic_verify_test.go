package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestPeriodicVerifyRefreshesWhenIntervalElapsed(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	t.Setenv("HOXI_OFFLINE", "")

	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/hoxi/device-tokens/verify" {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"valid": true,
			"user":  map[string]any{"id": 7, "email": "alice@hoxi.ai"},
		})
	}))
	defer ts.Close()

	prevInterval, prevTick, prevNow := periodicVerifyInterval, periodicVerifyTick, verifyNowFunc
	defer func() {
		periodicVerifyInterval = prevInterval
		periodicVerifyTick = prevTick
		verifyNowFunc = prevNow
	}()

	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	var currentTime atomic.Int64
	currentTime.Store(now.UnixNano())
	verifyNowFunc = func() time.Time { return time.Unix(0, currentTime.Load()).UTC() }
	periodicVerifyInterval = 6 * time.Hour
	periodicVerifyTick = 10 * time.Millisecond

	svc := NewService(nil)
	svc.SetServerBaseURL(ts.URL)
	svc.mu.Lock()
	svc.current = &StoredAuth{
		DeviceToken:    "hoxi_dt_test_periodic",
		User:           UserProfile{ID: 7, Email: "alice@hoxi.ai"},
		LastVerifiedAt: now,
		ServerBaseURL:  ts.URL,
	}
	svc.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.StartPeriodicVerify(ctx)

	// Not due yet: must not call upstream.
	time.Sleep(40 * time.Millisecond)
	if got := calls.Load(); got != 0 {
		t.Fatalf("expected 0 calls before interval elapsed, got %d", got)
	}

	// Advance wall clock by 7 hours (simulating overnight open/sleep-wake).
	currentTime.Store(now.Add(7 * time.Hour).UnixNano())
	deadline := time.Now().Add(2 * time.Second)
	for calls.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := calls.Load(); got < 1 {
		t.Fatalf("expected periodic verify to fire after wall-clock advance, got %d", got)
	}
}

func TestPeriodicVerifyRespectsOfflineMode(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	t.Setenv("HOXI_OFFLINE", "1")

	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	svc := NewService(nil)
	svc.SetServerBaseURL(ts.URL)
	svc.mu.Lock()
	svc.current = &StoredAuth{
		DeviceToken:   "hoxi_dt_offline",
		ServerBaseURL: ts.URL,
	}
	svc.mu.Unlock()

	svc.verifyIfDue()
	if got := calls.Load(); got != 0 {
		t.Fatalf("expected 0 verify calls in offline mode, got %d", got)
	}
}
