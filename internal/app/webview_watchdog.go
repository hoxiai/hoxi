package app

import (
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/diagnostics"
)

const (
	defaultWebViewHangThreshold  = 15 * time.Second
	defaultWebViewSnoozeDuration = 30 * time.Second
	defaultWebViewReloadGrace    = 5 * time.Second
	defaultWebViewReloadWindow   = 60 * time.Second
)

type webViewWatchdogAction int

const (
	webViewWatchdogNoop webViewWatchdogAction = iota
	webViewWatchdogSendProbe
	webViewWatchdogPromptRecovery
)

// webViewWatchdog detects sustained WKWebView main-thread freezes (for example
// when WebContent blocks in synchronous IPC to a wedged GPU or media process)
// using a low-frequency heartbeat probe and surfaces a non-blocking recovery
// choice instead of leaving the desktop window permanently frozen.
type webViewWatchdog struct {
	mu                sync.Mutex
	hangThreshold     time.Duration
	snoozeDuration    time.Duration
	reloadGrace       time.Duration
	reloadWindow      time.Duration
	probeSeq          uint64
	probeSentAt       time.Time
	promptShown       bool
	snoozedUntil      time.Time
	unresponsiveSince time.Time
	reloadEvents      []time.Time
	now               func() time.Time
}

func newWebViewWatchdog() *webViewWatchdog {
	return &webViewWatchdog{
		hangThreshold:  defaultWebViewHangThreshold,
		snoozeDuration: defaultWebViewSnoozeDuration,
		reloadGrace:    defaultWebViewReloadGrace,
		reloadWindow:   defaultWebViewReloadWindow,
		now:            time.Now,
	}
}

func (w *webViewWatchdog) tick(eligible bool) (webViewWatchdogAction, uint64, time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()

	now := w.now()
	if !eligible {
		if !w.promptShown {
			w.probeSentAt = time.Time{}
		}
		return webViewWatchdogNoop, 0, 0
	}
	if w.promptShown {
		return webViewWatchdogNoop, w.probeSeq, 0
	}
	if !w.snoozedUntil.IsZero() && now.Before(w.snoozedUntil) {
		return webViewWatchdogNoop, 0, 0
	}
	if w.probeSentAt.IsZero() {
		w.probeSeq++
		w.probeSentAt = now
		return webViewWatchdogSendProbe, w.probeSeq, 0
	}
	hungFor := now.Sub(w.probeSentAt)
	if hungFor >= w.hangThreshold {
		w.promptShown = true
		return webViewWatchdogPromptRecovery, w.probeSeq, hungFor
	}
	return webViewWatchdogNoop, w.probeSeq, hungFor
}

func (w *webViewWatchdog) recordPong(_ uint64) (dismissPrompt bool, recoveredAfter time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()

	now := w.now()
	if !w.probeSentAt.IsZero() {
		recoveredAfter = now.Sub(w.probeSentAt)
	}
	w.probeSentAt = time.Time{}
	w.unresponsiveSince = time.Time{}
	w.snoozedUntil = time.Time{}
	if w.promptShown {
		w.promptShown = false
		return true, recoveredAfter
	}
	return false, recoveredAfter
}

func (w *webViewWatchdog) recordProbeCancelled(seq uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if !w.promptShown && seq == w.probeSeq {
		w.probeSentAt = time.Time{}
	}
}

func (w *webViewWatchdog) recordSnooze() {
	w.mu.Lock()
	defer w.mu.Unlock()

	now := w.now()
	w.promptShown = false
	w.probeSentAt = time.Time{}
	w.snoozedUntil = now.Add(w.snoozeDuration)
}

func (w *webViewWatchdog) recordReloadRequested() int {
	w.mu.Lock()
	defer w.mu.Unlock()

	now := w.now()
	w.promptShown = false
	w.probeSentAt = time.Time{}
	w.unresponsiveSince = time.Time{}
	w.snoozedUntil = now.Add(w.reloadGrace)

	cutoff := now.Add(-w.reloadWindow)
	kept := w.reloadEvents[:0]
	for _, ts := range w.reloadEvents {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	w.reloadEvents = append(kept, now)
	return len(w.reloadEvents)
}

func (w *webViewWatchdog) recordUnresponsiveSignal() bool {
	w.mu.Lock()
	defer w.mu.Unlock()

	if !w.unresponsiveSince.IsZero() {
		return false
	}
	w.unresponsiveSince = w.now()
	return true
}

func (w *webViewWatchdog) recordResponsiveSignal() (dismissPrompt bool, wasUnresponsive bool) {
	w.mu.Lock()
	defer w.mu.Unlock()

	wasUnresponsive = !w.unresponsiveSince.IsZero()
	w.unresponsiveSince = time.Time{}
	w.probeSentAt = time.Time{}
	if w.promptShown {
		w.promptShown = false
		return true, wasUnresponsive
	}
	return false, wasUnresponsive
}

func (w *webViewWatchdog) recordProcessTerminated() (dismissPrompt bool) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.probeSentAt = time.Time{}
	w.unresponsiveSince = time.Time{}
	if w.promptShown {
		w.promptShown = false
		return true
	}
	return false
}

func (w *webViewWatchdog) recordPromptAborted() {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.promptShown = false
	w.probeSentAt = time.Time{}
}

var defaultWebViewWatchdog = newWebViewWatchdog()

func webViewWatchdogAlertCopy(locale string, hungSeconds int) (title, message, reloadBtn, waitBtn string) {
	if hungSeconds < 1 {
		hungSeconds = int(defaultWebViewHangThreshold / time.Second)
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(locale)), "zh") {
		return "界面暂时无响应",
			fmt.Sprintf("Hoxi 渲染进程已无响应 %d 秒。你可以立即重载界面（后台任务与终端会保持运行），或继续等待", hungSeconds),
			"立即重载界面",
			"继续等待"
	}
	return "Interface Not Responding",
		fmt.Sprintf("The Hoxi renderer has been unresponsive for %d seconds. You can reload the UI immediately (background tasks and terminals keep running) or keep waiting.", hungSeconds),
		"Reload UI",
		"Keep Waiting"
}

func handleWebViewWatchdogTick(eligible bool) (action int, seq uint64, hungSeconds int) {
	act, probeSeq, hungFor := defaultWebViewWatchdog.tick(eligible)
	secs := int(hungFor.Round(time.Second) / time.Second)
	if act == webViewWatchdogPromptRecovery {
		entry := diagnostics.Entry{
			Kind:    "system",
			Level:   "ERROR",
			Source:  "webview",
			Message: fmt.Sprintf("webcontent renderer unresponsive for %ds (probe=%d); presenting recovery sheet", secs, probeSeq),
		}
		go diagnostics.Record(entry)
		slog.Default().Error("wkwebview renderer unresponsive; presenting recovery sheet",
			"hungSeconds", secs,
			"probeSeq", probeSeq,
		)
	}
	return int(act), probeSeq, secs
}

func handleWebViewWatchdogPong(seq uint64) bool {
	dismiss, recoveredAfter := defaultWebViewWatchdog.recordPong(seq)
	if dismiss {
		secs := int(recoveredAfter.Round(time.Second) / time.Second)
		entry := diagnostics.Entry{
			Kind:    "system",
			Level:   "INFO",
			Source:  "webview",
			Message: fmt.Sprintf("webcontent renderer recovered after %ds; dismissed recovery sheet", secs),
		}
		go diagnostics.Record(entry)
	}
	return dismiss
}

func handleWebViewWatchdogProbeCancelled(seq uint64) {
	defaultWebViewWatchdog.recordProbeCancelled(seq)
}

func handleWebViewWatchdogDecision(reload bool, pid int) {
	if reload {
		count := defaultWebViewWatchdog.recordReloadRequested()
		entry := diagnostics.Entry{
			Kind:    "system",
			Level:   "WARN",
			Source:  "webview",
			Message: fmt.Sprintf("user requested renderer recovery reload (pid=%d, reloadsInWindow=%d)", pid, count),
		}
		go diagnostics.Record(entry)
		slog.Default().Warn("user requested wkwebview renderer recovery reload",
			"webContentPID", pid,
			"reloadsInWindow", count,
		)
		return
	}
	defaultWebViewWatchdog.recordSnooze()
	entry := diagnostics.Entry{
		Kind:    "system",
		Level:   "INFO",
		Source:  "webview",
		Message: fmt.Sprintf("user chose to keep waiting for unresponsive renderer (snooze=%s)", defaultWebViewSnoozeDuration),
	}
	go diagnostics.Record(entry)
}

func handleWebViewUnresponsiveSignal() {
	if !defaultWebViewWatchdog.recordUnresponsiveSignal() {
		return
	}
	entry := diagnostics.Entry{
		Kind:    "system",
		Level:   "WARN",
		Source:  "webview",
		Message: "webkit reported webcontent process became unresponsive",
	}
	go diagnostics.Record(entry)
}

func handleWebViewResponsiveSignal() bool {
	dismiss, wasUnresponsive := defaultWebViewWatchdog.recordResponsiveSignal()
	if wasUnresponsive || dismiss {
		entry := diagnostics.Entry{
			Kind:    "system",
			Level:   "INFO",
			Source:  "webview",
			Message: "webkit reported webcontent process became responsive again",
		}
		go diagnostics.Record(entry)
	}
	return dismiss
}

func notifyWebViewWatchdogTerminated() {
	if defaultWebViewWatchdog.recordProcessTerminated() {
		dismissNativeWebViewWatchdogSheet()
	}
}
