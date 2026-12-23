package app

import (
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/diagnostics"
)

const defaultWebContentRecoveryWindow = 60 * time.Second

var defaultWebContentRecoveryDelays = []time.Duration{
	300 * time.Millisecond,
	1000 * time.Millisecond,
	2500 * time.Millisecond,
}

// webContentRecovery bounds automatic WKWebView reloads when macOS terminates
// the WebContent renderer process (e.g. under memory pressure or XPC timeout)
// so transient crashes recover cleanly without entering an infinite reload loop.
type webContentRecovery struct {
	mu     sync.Mutex
	window time.Duration
	delays []time.Duration
	events []time.Time
	now    func() time.Time
}

func newWebContentRecovery() *webContentRecovery {
	return &webContentRecovery{
		window: defaultWebContentRecoveryWindow,
		delays: append([]time.Duration(nil), defaultWebContentRecoveryDelays...),
		now:    time.Now,
	}
}

func (r *webContentRecovery) recordTermination() (attempt int, shouldReload bool, delay time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()

	now := r.now()
	cutoff := now.Add(-r.window)
	kept := r.events[:0]
	for _, ts := range r.events {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	r.events = append(kept, now)
	attempt = len(r.events)
	if attempt <= len(r.delays) {
		return attempt, true, r.delays[attempt-1]
	}
	return attempt, false, 0
}

var defaultWebContentRecovery = newWebContentRecovery()

// handleWebContentProcessTerminated logs the WebContent crash to diagnostics
// and returns the reload delay in milliseconds, or -1 if automatic reloads
// have reached the burst cap.
func handleWebContentProcessTerminated() int {
	notifyWebViewWatchdogTerminated()
	attempt, shouldReload, delay := defaultWebContentRecovery.recordTermination()
	if !shouldReload {
		diagnostics.Record(diagnostics.Entry{
			Kind:    "system",
			Level:   "ERROR",
			Source:  "webview",
			Message: fmt.Sprintf("webcontent process terminated (%d times within %s); pausing automatic reload", attempt, defaultWebContentRecoveryWindow),
		})
		slog.Default().Error("wkwebview webcontent process terminated repeatedly; pausing automatic reload",
			"attemptsInWindow", attempt,
			"window", defaultWebContentRecoveryWindow.String(),
		)
		return -1
	}

	delayMs := int(delay / time.Millisecond)
	diagnostics.Record(diagnostics.Entry{
		Kind:    "system",
		Level:   "WARN",
		Source:  "webview",
		Message: fmt.Sprintf("webcontent process terminated (attempt %d/%d within %s); scheduling reload in %dms", attempt, len(defaultWebContentRecoveryDelays), defaultWebContentRecoveryWindow, delayMs),
	})
	slog.Default().Warn("wkwebview webcontent process terminated; scheduling controlled reload",
		"attempt", attempt,
		"maxAttempts", len(defaultWebContentRecoveryDelays),
		"delayMs", delayMs,
	)
	return delayMs
}
