//go:build darwin && cgo

package app

import (
	"testing"
	"time"
)

func TestWebViewMemoryGuard(t *testing.T) {
	var guard webViewMemoryGuard
	start := time.Unix(0, 0)
	for _, tc := range []struct {
		sec      int
		bytes    uint64
		pressure bool
		want     int
	}{
		{0, webViewTrimBytes - 1, false, -1},
		{15, webViewTrimBytes, false, 1},
		{30, webViewTrimBytes - 1, false, -1}, // no oscillation near the threshold
		{45, webViewHighBytes, false, 2},
		{50, webViewHighBytes - 1, false, -1}, // stay high, don't flash the notice
		{60, webViewHighBytes - 1, false, 2},  // repeat trim before reaching 4 GiB
		{65, webViewWarnClear, false, 1},
		{105, 14 << 30, false, 2},
		{120, webViewTrimBytes, false, 1},
		{135, webViewRecoverBytes, false, 0},
		{150, 0, false, -1},
		{165, 0, true, 1}, // system signal even without renderer measurement
		{180, 1 << 30, true, -1},
		{195, 0, false, 0},
		{210, 16 << 30, false, 2}, // burst crossing both thresholds
		{225, 1 << 30, false, 0},  // new, small renderer
	} {
		if got := guard.sample(start.Add(time.Duration(tc.sec)*time.Second), tc.bytes, tc.pressure); got != tc.want {
			t.Fatalf("after %ds: got %d, want %d", tc.sec, got, tc.want)
		}
	}
}

func TestWebViewMemoryBeforeBackgroundLimit(t *testing.T) {
	var guard webViewMemoryGuard
	start := time.Unix(0, 0)
	// A foreground page may already be above the inactive limit by the time
	// macOS notifies the host that its window has been hidden.
	for i, sample := range []struct{ mib, want int }{
		{1024, -1}, {1536, 1}, {3072, 2}, {3050, -1}, {3100, -1},
		{6066, 2}, {200, 0},
	} {
		if got := guard.sample(start.Add(time.Duration(i)*5*time.Second), uint64(sample.mib)<<20, false); got != sample.want {
			t.Fatalf("at %d MiB: got %d, want %d", sample.mib, got, sample.want)
		}
	}
}
