//go:build darwin && cgo

package app

import "C"

import (
	"fmt"
	"time"

	"github.com/hoxiai/hoxi/internal/diagnostics"
)

// These are Hoxi's early intervention thresholds for the renderer's physical
// footprint, independent of the Go runtime and of WebKit's device-specific limit.
const (
	webViewRecoverBytes = 2 << 30
	webViewTrimBytes    = 3 << 30
	webViewHighBytes    = 6 << 30
)

type webViewMemoryGuard struct {
	level int
	sent  time.Time
}

// A zero reading means per-renderer measurement is unavailable. In that case
// macOS pressure notifications still enable and disable the lightweight UI.
// Refresh the signal once a minute while high, including after a page reload.
func (g *webViewMemoryGuard) sample(now time.Time, bytes uint64, pressure bool) int {
	next := 0
	switch {
	case bytes >= webViewHighBytes:
		next = 2
	case pressure || bytes >= webViewTrimBytes || (g.level > 0 && bytes > webViewRecoverBytes):
		next = 1
	}
	if next == g.level && (next == 0 || now.Sub(g.sent) < time.Minute) {
		return -1
	}
	g.level, g.sent = next, now
	return next
}

// Called only on the Cocoa main queue, for the single Wails window.
var rendererMemory webViewMemoryGuard

//export hoxiGoWebViewMemory
func hoxiGoWebViewMemory(footprint C.ulonglong, pressure C.int) C.int {
	previous := rendererMemory.level
	level := rendererMemory.sample(time.Now(), uint64(footprint), pressure != 0)
	if level >= 0 && level != previous {
		entry := diagnostics.Entry{
			Kind: "system", Level: "INFO", Source: "webview",
			Message: fmt.Sprintf("renderer memory mode %d (footprint MiB=%d, system pressure=%t)", level, footprint>>20, pressure != 0),
		}
		go diagnostics.Record(entry)
	}
	return C.int(level)
}
