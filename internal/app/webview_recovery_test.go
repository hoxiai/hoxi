package app

import (
	"testing"
	"time"
)

func TestWebContentRecoveryBackoffAndCap(t *testing.T) {
	now := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	r := newWebContentRecovery()
	r.now = func() time.Time { return now }

	wantDelays := []time.Duration{
		300 * time.Millisecond,
		1000 * time.Millisecond,
		2500 * time.Millisecond,
	}
	for i, want := range wantDelays {
		attempt, shouldReload, delay := r.recordTermination()
		if attempt != i+1 || !shouldReload || delay != want {
			t.Fatalf("crash %d: got (%d, %v, %v), want (%d, true, %v)", i+1, attempt, shouldReload, delay, i+1, want)
		}
		now = now.Add(5 * time.Second)
	}

	// 4th termination inside the 60s window must stop automatic reload.
	attempt, shouldReload, delay := r.recordTermination()
	if attempt != 4 || shouldReload || delay != 0 {
		t.Fatalf("crash 4: got (%d, %v, %v), want (4, false, 0)", attempt, shouldReload, delay)
	}

	// After the 60s sliding window expires, automatic recovery resets cleanly.
	now = now.Add(61 * time.Second)
	attempt, shouldReload, delay = r.recordTermination()
	if attempt != 1 || !shouldReload || delay != wantDelays[0] {
		t.Fatalf("after window expiry: got (%d, %v, %v), want (1, true, %v)", attempt, shouldReload, delay, wantDelays[0])
	}
}
