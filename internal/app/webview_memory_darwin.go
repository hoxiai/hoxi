//go:build darwin && cgo

package app

import "C"

import (
	"fmt"
	"time"

	"github.com/hoxiai/hoxi/internal/diagnostics"
)

// An active page may immediately face a lower limit when hidden. Start
// shedding work while visible, well below the observed 4 GiB inactive limit.
// Leave separate recovery margins so a busy page doesn't flash warnings.
const (
	webViewRecoverBytes = 1 << 30
	webViewTrimBytes    = 1536 << 20
	webViewWarnClear    = 2 << 30
	webViewHighBytes    = 3 << 30
)

type webViewMemoryGuard struct {
	level int
	sent  time.Time
}

// A zero reading means per-renderer measurement is unavailable. In that case
// macOS pressure notifications still enable and disable the lightweight UI.
// Retry reclamation more often while high, including after a page reload.
func (g *webViewMemoryGuard) sample(now time.Time, bytes uint64, pressure bool) int {
	next := 0
	interval := time.Minute
	switch {
	case bytes >= webViewHighBytes || (g.level == 2 && bytes > webViewWarnClear):
		next = 2
		interval = 15 * time.Second
	case pressure || bytes >= webViewTrimBytes || (g.level > 0 && bytes > webViewRecoverBytes):
		next = 1
	}
	if next == g.level && (next == 0 || now.Sub(g.sent) < interval) {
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
