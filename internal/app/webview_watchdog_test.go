package app

import (
	"strings"
	"testing"
	"time"
)

func TestWebViewWatchdogNormalHeartbeatDoesNotPrompt(t *testing.T) {
	now := time.Date(2026, 12, 23, 17, 0, 0, 0, time.UTC)
	w := newWebViewWatchdog()
	w.now = func() time.Time { return now }

	act, seq, _ := w.tick(true)
	if act != webViewWatchdogSendProbe || seq != 1 {
		t.Fatalf("first tick = (%d, %d), want (SendProbe, 1)", act, seq)
	}

	now = now.Add(200 * time.Millisecond)
	if dismiss, _ := w.recordPong(seq); dismiss {
		t.Fatal("normal pong should not request sheet dismissal")
	}

	now = now.Add(5 * time.Second)
	act, seq, _ = w.tick(true)
	if act != webViewWatchdogSendProbe || seq != 2 {
		t.Fatalf("second tick after pong = (%d, %d), want (SendProbe, 2)", act, seq)
	}
}

func TestWebViewWatchdogSustainedHangPromptsAndAutoDismissesOnLatePong(t *testing.T) {
	now := time.Date(2026, 12, 23, 17, 0, 0, 0, time.UTC)
	w := newWebViewWatchdog()
	w.now = func() time.Time { return now }

	act, seq, _ := w.tick(true)
	if act != webViewWatchdogSendProbe {
		t.Fatalf("initial tick = %d, want SendProbe", act)
	}

	now = now.Add(10 * time.Second)
	act, _, hung := w.tick(true)
	if act != webViewWatchdogNoop || hung != 10*time.Second {
		t.Fatalf("10s tick = (%d, %v), want (Noop, 10s)", act, hung)
	}

	now = now.Add(5 * time.Second)
	act, _, hung = w.tick(true)
	if act != webViewWatchdogPromptRecovery || hung != 15*time.Second {
		t.Fatalf("15s tick = (%d, %v), want (PromptRecovery, 15s)", act, hung)
	}

	// Duplicate ticks while prompt is visible stay quiet.
	now = now.Add(5 * time.Second)
	if act, _, _ = w.tick(true); act != webViewWatchdogNoop {
		t.Fatalf("tick while prompt shown = %d, want Noop", act)
	}

	// Late pong proves renderer recovered and dismisses the prompt.
	dismiss, recovered := w.recordPong(seq)
	if !dismiss || recovered != 20*time.Second {
		t.Fatalf("late pong = (%v, %v), want (true, 20s)", dismiss, recovered)
	}
}

func TestWebViewWatchdogSnoozeAndReloadResetState(t *testing.T) {
	now := time.Date(2026, 12, 23, 17, 0, 0, 0, time.UTC)
	w := newWebViewWatchdog()
	w.now = func() time.Time { return now }

	w.tick(true)
	now = now.Add(15 * time.Second)
	if act, _, _ := w.tick(true); act != webViewWatchdogPromptRecovery {
		t.Fatalf("expected PromptRecovery, got %d", act)
	}

	// User chooses "Keep Waiting": snoozed for 30s.
	w.recordSnooze()
	now = now.Add(25 * time.Second)
	if act, _, _ := w.tick(true); act != webViewWatchdogNoop {
		t.Fatalf("tick inside snooze window = %d, want Noop", act)
	}

	now = now.Add(5 * time.Second)
	if act, _, _ := w.tick(true); act != webViewWatchdogSendProbe {
		t.Fatalf("tick after snooze = %d, want SendProbe", act)
	}
	now = now.Add(15 * time.Second)
	if act, _, _ := w.tick(true); act != webViewWatchdogPromptRecovery {
		t.Fatalf("second hang after snooze = %d, want PromptRecovery", act)
	}

	// User chooses "Reload UI": brief grace period and tracked reload count.
	if count := w.recordReloadRequested(); count != 1 {
		t.Fatalf("reload count = %d, want 1", count)
	}
	now = now.Add(2 * time.Second)
	if act, _, _ := w.tick(true); act != webViewWatchdogNoop {
		t.Fatalf("tick during reload grace = %d, want Noop", act)
	}
	now = now.Add(4 * time.Second)
	if act, _, _ := w.tick(true); act != webViewWatchdogSendProbe {
		t.Fatalf("tick after reload grace = %d, want SendProbe", act)
	}
}

func TestWebViewWatchdogIneligibleWindowDoesNotAccumulateHang(t *testing.T) {
	now := time.Date(2026, 12, 23, 17, 0, 0, 0, time.UTC)
	w := newWebViewWatchdog()
	w.now = func() time.Time { return now }

	w.tick(true)
	now = now.Add(10 * time.Second)
	// Window minimized / hidden / modal dialog active.
	if act, _, _ := w.tick(false); act != webViewWatchdogNoop {
		t.Fatalf("ineligible tick = %d, want Noop", act)
	}
	now = now.Add(20 * time.Second)
	// Becoming eligible again starts a fresh probe instead of false-prompting.
	if act, _, _ := w.tick(true); act != webViewWatchdogSendProbe {
		t.Fatalf("tick after returning visible = %d, want SendProbe", act)
	}
}

func TestWebViewWatchdogProcessTerminatedAndWebKitSignals(t *testing.T) {
	now := time.Date(2026, 12, 23, 17, 0, 0, 0, time.UTC)
	w := newWebViewWatchdog()
	w.now = func() time.Time { return now }

	if !w.recordUnresponsiveSignal() {
		t.Fatal("first unresponsive signal should report new episode")
	}
	if w.recordUnresponsiveSignal() {
		t.Fatal("duplicate unresponsive signal should be deduplicated")
	}

	w.tick(true)
	now = now.Add(15 * time.Second)
	if act, _, _ := w.tick(true); act != webViewWatchdogPromptRecovery {
		t.Fatalf("expected PromptRecovery, got %d", act)
	}

	if dismiss := w.recordProcessTerminated(); !dismiss {
		t.Fatal("process termination while prompt open should dismiss prompt")
	}
	if dismiss := w.recordProcessTerminated(); dismiss {
		t.Fatal("second process termination should not request dismissal")
	}

	w.tick(true)
	now = now.Add(15 * time.Second)
	w.tick(true)
	w.recordPromptAborted()
	if act, _, _ := w.tick(true); act != webViewWatchdogSendProbe {
		t.Fatalf("after prompt abort, next tick should probe again, got %d", act)
	}

	w.recordUnresponsiveSignal()
	now = now.Add(15 * time.Second)
	w.tick(true)
	dismiss, wasUnresponsive := w.recordResponsiveSignal()
	if !dismiss || !wasUnresponsive {
		t.Fatalf("responsive signal = (%v, %v), want (true, true)", dismiss, wasUnresponsive)
	}
}

func TestWebViewWatchdogAlertCopy(t *testing.T) {
	titleZh, msgZh, reloadZh, waitZh := webViewWatchdogAlertCopy("zh-CN", 18)
	if !strings.Contains(titleZh, "无响应") || !strings.Contains(msgZh, "18") || reloadZh == "" || waitZh == "" {
		t.Fatalf("unexpected zh-CN copy: %q %q %q %q", titleZh, msgZh, reloadZh, waitZh)
	}
	titleEn, msgEn, reloadEn, waitEn := webViewWatchdogAlertCopy("en-US", 20)
	if !strings.Contains(titleEn, "Not Responding") || !strings.Contains(msgEn, "20") || reloadEn == "" || waitEn == "" {
		t.Fatalf("unexpected en-US copy: %q %q %q %q", titleEn, msgEn, reloadEn, waitEn)
	}
}

func TestWebViewWatchdogProbeCancelledAndLatePongClearsSnooze(t *testing.T) {
	now := time.Date(2026, 12, 23, 17, 0, 0, 0, time.UTC)
	w := newWebViewWatchdog()
	w.now = func() time.Time { return now }

	act, seq, _ := w.tick(true)
	if act != webViewWatchdogSendProbe || seq != 1 {
		t.Fatalf("tick = (%d, %d), want (SendProbe, 1)", act, seq)
	}
	// Navigation cancels the in-flight JS evaluation: probe resets instead of aging to a false hang.
	now = now.Add(5 * time.Second)
	w.recordProbeCancelled(seq)
	now = now.Add(12 * time.Second)
	if act, seq, _ = w.tick(true); act != webViewWatchdogSendProbe || seq != 2 {
		t.Fatalf("after cancelled probe, tick = (%d, %d), want (SendProbe, 2)", act, seq)
	}

	// Trigger prompt, snooze, then receive late pong -> snooze clears immediately.
	now = now.Add(15 * time.Second)
	if act, _, _ = w.tick(true); act != webViewWatchdogPromptRecovery {
		t.Fatalf("expected PromptRecovery, got %d", act)
	}
	w.recordSnooze()
	now = now.Add(2 * time.Second)
	w.recordPong(seq)
	now = now.Add(5 * time.Second)
	if act, _, _ = w.tick(true); act != webViewWatchdogSendProbe {
		t.Fatalf("after live pong clears snooze, tick = %d, want SendProbe", act)
	}
}
