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
		{60, 14 << 30, false, -1},
		{105, 14 << 30, false, 2}, // repeat trim if pressure persists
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
