package computer

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

type tieredDesktop struct {
	*fakeDesktop
	semMu        sync.Mutex
	semanticOps  []Action
	bgOps        []Action
	semanticErr  error
	bgErr        error
	idleMu       sync.Mutex
	idleFn       func() time.Duration
	onSemantic   func(Action)
	onBackground func(Action)
}

func (d *tieredDesktop) SemanticInput(_ context.Context, _ App, _ Window, _ Element, a Action) error {
	d.semMu.Lock()
	d.semanticOps = append(d.semanticOps, a)
	err := d.semanticErr
	cb := d.onSemantic
	d.semMu.Unlock()
	if cb != nil {
		cb(a)
	}
	return err
}

func (d *tieredDesktop) BackgroundInput(_ context.Context, _ App, _ Window, _ Element, a Action) error {
	d.semMu.Lock()
	d.bgOps = append(d.bgOps, a)
	err := d.bgErr
	cb := d.onBackground
	d.semMu.Unlock()
	if cb != nil {
		cb(a)
	}
	return err
}

func (d *tieredDesktop) UserIdleDuration(_ context.Context) (time.Duration, error) {
	d.idleMu.Lock()
	fn := d.idleFn
	d.idleMu.Unlock()
	if fn != nil {
		return fn(), nil
	}
	return 10 * time.Second, nil
}

func tieredFixture(t *testing.T) (*Service, *tieredDesktop, Scope) {
	t.Helper()
	base := &fakeDesktop{app: App{ID: "target", PID: 1234, Name: "Fixture", BundleID: "test.fixture", Started: "one", Path: "/fixture"}}
	desktop := &tieredDesktop{fakeDesktop: base}
	s := newService(desktop)
	s.userIdleThreshold = 40 * time.Millisecond
	s.userYieldTimeout = 160 * time.Millisecond
	s.userIdlePollInterval = 15 * time.Millisecond
	scope := Scope{SessionID: "ses_tiered", Directory: "/repo"}
	if _, err := s.Authorize(context.Background(), scope, "target"); err != nil {
		t.Fatal(err)
	}
	return s, desktop, scope
}

func TestThreeTierAutoModePrefersSemanticThenBackgroundScrollThenForeground(t *testing.T) {
	s, d, scope := tieredFixture(t)

	// 1. Click by elementID uses Tier 1 Semantic without ever touching foreground Input.
	snap, err := s.Observe(context.Background(), scope, "", false)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := s.ExecuteAndObserve(context.Background(), scope, Action{
		Action:        "click",
		ObservationID: snap.ObservationID,
		WindowID:      "one",
		ElementID:     2,
	}, false, false)
	if err != nil || receipt.InputStatus != "dispatched" || receipt.DispatchTier != DispatchTierSemantic || receipt.FallbackReason != "" {
		t.Fatalf("expected semantic click receipt, got %+v err=%v", receipt, err)
	}
	if len(d.semanticOps) != 1 || d.inputs != 0 || len(d.bgOps) != 0 {
		t.Fatalf("expected 1 semantic op and 0 foreground/bg ops; sem=%d fg=%d bg=%d", len(d.semanticOps), d.inputs, len(d.bgOps))
	}
	if g := s.Current(scope); g == nil || g.LastDispatchTier != DispatchTierSemantic || g.ExecutionMode != ExecutionModeAuto || !g.YieldToUser {
		t.Fatalf("unexpected grant state after semantic click: %+v", g)
	}

	// 2. Type with Clear=true by elementID uses Tier 1 Semantic.
	receipt2, err := s.ExecuteAndObserve(context.Background(), scope, Action{
		Action:        "type",
		ObservationID: receipt.Snapshot.ObservationID,
		WindowID:      "one",
		ElementID:     1,
		Text:          "hello",
		Clear:         true,
	}, false, false)
	if err != nil || receipt2.DispatchTier != DispatchTierSemantic || d.inputs != 0 {
		t.Fatalf("expected semantic type, got %+v err=%v fg=%d", receipt2, err, d.inputs)
	}

	// 3. Scroll uses Tier 2 Background without touching foreground Input.
	receipt3, err := s.ExecuteAndObserve(context.Background(), scope, Action{
		Action:        "scroll",
		ObservationID: receipt2.Snapshot.ObservationID,
		WindowID:      "one",
		X:             50,
		Y:             60,
		DeltaY:        120,
	}, false, false)
	if err != nil || receipt3.DispatchTier != DispatchTierBackground || len(d.bgOps) != 1 || d.inputs != 0 {
		t.Fatalf("expected background scroll, got %+v err=%v bg=%d fg=%d", receipt3, err, len(d.bgOps), d.inputs)
	}

	// 4. Semantic returning ErrSemanticUnsupported cleanly falls back to Foreground with fallbackReason.
	d.semanticErr = ErrSemanticUnsupported
	receipt4, err := s.ExecuteAndObserve(context.Background(), scope, Action{
		Action:        "click",
		ObservationID: receipt3.Snapshot.ObservationID,
		WindowID:      "one",
		ElementID:     2,
	}, false, false)
	if err != nil || receipt4.DispatchTier != DispatchTierForeground || receipt4.FallbackReason != "semantic_action_unsupported" || d.inputs != 1 {
		t.Fatalf("expected foreground fallback, got %+v err=%v fg=%d", receipt4, err, d.inputs)
	}

	// 5. Type with non-empty field and Clear=false is NOT a semantic candidate (never guesses caret); falls back cleanly.
	d.semanticErr = nil
	semBefore := len(d.semanticOps)
	receipt5, err := s.ExecuteAndObserve(context.Background(), scope, Action{
		Action:        "type",
		ObservationID: receipt4.Snapshot.ObservationID,
		WindowID:      "one",
		ElementID:     1,
		Text:          "append",
		Clear:         false,
	}, false, false)
	if err != nil || receipt5.DispatchTier != DispatchTierForeground || len(d.semanticOps) != semBefore {
		t.Fatalf("expected non-empty clear=false type to skip semantic and use foreground, got %+v err=%v", receipt5, err)
	}

	// 6. Pre-dispatch refusal (e.g. secure field) stops without foreground fallback and keeps InputStatus empty.
	d.semanticErr = errors.New("secure_field_requires_manual_input")
	fgBefore := d.inputs
	receiptSecure, err := s.ExecuteAndObserve(context.Background(), scope, Action{
		Action:        "type",
		ObservationID: receipt5.Snapshot.ObservationID,
		WindowID:      "one",
		ElementID:     1,
		Text:          "secret",
		Clear:         true,
	}, false, false)
	if err == nil || !strings.Contains(err.Error(), "secure_field_requires_manual_input") || receiptSecure.InputStatus != "" || d.inputs != fgBefore {
		t.Fatalf("pre-dispatch secure refusal must not mark uncertain or fall back: receipt=%+v err=%v fg=%d->%d", receiptSecure, err, fgBefore, d.inputs)
	}

	// 7. Hard post-mutation semantic failure (partial mutation) MUST NOT fall back to foreground and must mark uncertain.
	snap6, err := s.Observe(context.Background(), scope, "", false)
	if err != nil {
		t.Fatal(err)
	}
	d.semanticErr = errors.New("semantic_type_partial_mutation")
	receipt6, err := s.ExecuteAndObserve(context.Background(), scope, Action{
		Action:        "type",
		ObservationID: snap6.ObservationID,
		WindowID:      "one",
		ElementID:     1,
		Text:          "mutated",
		Clear:         true,
	}, false, false)
	if err == nil || !strings.Contains(err.Error(), "semantic_type_partial_mutation") || receipt6.InputStatus != "uncertain" || d.inputs != fgBefore {
		t.Fatalf("hard semantic failure must stop without foreground fallback: receipt=%+v err=%v fg=%d->%d", receipt6, err, fgBefore, d.inputs)
	}
}

func TestBackgroundOnlyModeNeverActivatesForeground(t *testing.T) {
	s, d, scope := tieredFixture(t)
	if err := s.SetExecutionMode(scope, ExecutionModeBackground); err != nil {
		t.Fatal(err)
	}

	// Rejects focus, drag, move before any dispatch (InputStatus stays empty).
	for _, op := range []Action{
		{Action: "focus"},
		{Action: "move", X: 10, Y: 10},
		{Action: "drag", X: 10, Y: 10, EndX: 40, EndY: 40},
	} {
		snap, err := s.Observe(context.Background(), scope, "", false)
		if err != nil {
			t.Fatal(err)
		}
		op.ObservationID, op.WindowID = snap.ObservationID, "one"
		receipt, err := s.ExecuteAndObserve(context.Background(), scope, op, false, false)
		if err == nil || err.Error() != "action_not_supported_in_background_mode" || receipt.InputStatus != "" || d.inputs != 0 {
			t.Fatalf("action %s should be rejected cleanly in background mode: receipt=%+v err=%v fg=%d", op.Action, receipt, err, d.inputs)
		}
	}

	// Click by elementID tries semantic first, then falls through to BackgroundInput when semantic unsupported.
	d.semanticErr = ErrSemanticUnsupported
	snap, err := s.Observe(context.Background(), scope, "", false)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := s.ExecuteAndObserve(context.Background(), scope, Action{
		Action:        "click",
		ObservationID: snap.ObservationID,
		WindowID:      "one",
		ElementID:     2,
	}, false, false)
	if err != nil || receipt.DispatchTier != DispatchTierBackground || len(d.bgOps) != 1 || d.inputs != 0 {
		t.Fatalf("expected background click fallback without foreground, got %+v err=%v fg=%d", receipt, err, d.inputs)
	}

	// When BackgroundBackend rejects with ErrBackgroundUnsupported, strict background mode refuses instead of stealing focus.
	d.bgErr = ErrBackgroundUnsupported
	receipt2, err := s.ExecuteAndObserve(context.Background(), scope, Action{
		Action:        "click",
		ObservationID: receipt.Snapshot.ObservationID,
		WindowID:      "one",
		X:             20,
		Y:             20,
	}, false, false)
	if err == nil || err.Error() != "background_mode_requires_foreground" || receipt2.InputStatus != "" || d.inputs != 0 {
		t.Fatalf("expected clean background_mode_requires_foreground refusal, got %+v err=%v fg=%d", receipt2, err, d.inputs)
	}

	// Post-click focus verification failure on coordinate type(clear=true) marks uncertain and never falls back to foreground.
	snapFocus, err := s.Observe(context.Background(), scope, "", false)
	if err != nil {
		t.Fatal(err)
	}
	d.bgErr = errors.New("type_target_focus_changed")
	receiptFocus, err := s.ExecuteAndObserve(context.Background(), scope, Action{
		Action:        "type",
		ObservationID: snapFocus.ObservationID,
		WindowID:      "one",
		X:             40,
		Y:             40,
		PointProvided: true,
		Text:          "replace",
		Clear:         true,
	}, false, false)
	if err == nil || !strings.Contains(err.Error(), "type_target_focus_changed") || receiptFocus.InputStatus != "uncertain" || d.inputs != 0 {
		t.Fatalf("expected uncertain refusal when background clear focus is not a text input: receipt=%+v err=%v fg=%d", receiptFocus, err, d.inputs)
	}
	d.bgErr = nil

	// Backend without BackgroundBackend (e.g. Windows non-UIA action) also refuses cleanly without touching foreground.
	plainService, plainFake, plainScope := desktopFixture(t)
	if err := plainService.SetExecutionMode(plainScope, ExecutionModeBackground); err != nil {
		t.Fatal(err)
	}
	plainAction := observeAction(t, plainService, plainScope)
	plainReceipt, err := plainService.ExecuteAndObserve(context.Background(), plainScope, plainAction, false, false)
	if err == nil || err.Error() != "background_mode_requires_foreground" || plainReceipt.InputStatus != "" || plainFake.inputs != 0 {
		t.Fatalf("expected clean refusal on non-background backend, got %+v err=%v fg=%d", plainReceipt, err, plainFake.inputs)
	}
}

func TestForegroundModeBypassesSemanticAndBackground(t *testing.T) {
	s, d, scope := tieredFixture(t)
	if err := s.SetExecutionMode(scope, ExecutionModeForeground); err != nil {
		t.Fatal(err)
	}
	snap, err := s.Observe(context.Background(), scope, "", false)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := s.ExecuteAndObserve(context.Background(), scope, Action{
		Action:        "click",
		ObservationID: snap.ObservationID,
		WindowID:      "one",
		ElementID:     2,
	}, false, false)
	if err != nil || receipt.DispatchTier != DispatchTierForeground || len(d.semanticOps) != 0 || len(d.bgOps) != 0 || d.inputs != 1 {
		t.Fatalf("foreground mode should bypass semantic/background: %+v err=%v sem=%d bg=%d fg=%d", receipt, err, len(d.semanticOps), len(d.bgOps), d.inputs)
	}
}

func TestForegroundYieldsToActiveHumanWithoutStallingOnOwnInput(t *testing.T) {
	s, d, scope := tieredFixture(t)
	if err := s.SetExecutionMode(scope, ExecutionModeForeground); err != nil {
		t.Fatal(err)
	}

	// 1. User is actively typing for two polls, then pauses -> waits cleanly and succeeds.
	var polls int
	var sawYielding bool
	d.idleFn = func() time.Duration {
		polls++
		if polls <= 2 {
			if polls == 2 {
				if g := s.Current(scope); g != nil && g.YieldingToUser {
					sawYielding = true
				}
			}
			return 5 * time.Millisecond
		}
		return 100 * time.Millisecond
	}
	snap, err := s.Observe(context.Background(), scope, "", false)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := s.ExecuteAndObserve(context.Background(), scope, Action{
		Action:        "click",
		ObservationID: snap.ObservationID,
		WindowID:      "one",
		X:             15,
		Y:             25,
	}, false, false)
	if err != nil || receipt.DispatchTier != DispatchTierForeground || !sawYielding {
		t.Fatalf("expected yield then dispatch: receipt=%+v err=%v sawYielding=%v polls=%d", receipt, err, sawYielding, polls)
	}
	if g := s.Current(scope); g == nil || g.YieldingToUser || g.InFlight {
		t.Fatalf("expected clean post-execution grant telemetry: %+v", g)
	}

	// 2. Immediately after Hoxi's OWN foreground dispatch, small idle from Hoxi's own synthetic event must NOT stall.
	polls = 0
	d.idleFn = func() time.Duration {
		polls++
		return 5 * time.Millisecond
	}
	receipt2, err := s.ExecuteAndObserve(context.Background(), scope, Action{
		Action:        "click",
		ObservationID: receipt.Snapshot.ObservationID,
		WindowID:      "one",
		X:             15,
		Y:             25,
	}, false, false)
	if err != nil || polls != 1 {
		t.Fatalf("consecutive AI action should not stall on its own synthetic input: err=%v polls=%d", err, polls)
	}

	// 3. When human remains active past timeout (after lastSyntheticForegroundAt + slack), defers cleanly with 0 inputs.
	s.mu.Lock()
	s.lastSyntheticForegroundAt = time.Now().Add(-5 * time.Second)
	s.mu.Unlock()
	d.idleFn = func() time.Duration { return 5 * time.Millisecond }
	fgBefore := d.inputs
	receipt3, err := s.ExecuteAndObserve(context.Background(), scope, Action{
		Action:        "click",
		ObservationID: receipt2.Snapshot.ObservationID,
		WindowID:      "one",
		X:             15,
		Y:             25,
	}, false, false)
	if !errors.Is(err, ErrUserActiveDeferred) || receipt3.InputStatus != "" || d.inputs != fgBefore {
		t.Fatalf("expected ErrUserActiveDeferred with zero dispatch: receipt=%+v err=%v fg=%d->%d", receipt3, err, fgBefore, d.inputs)
	}

	// 4. Disabling YieldToUser dispatches immediately even while user idle is small.
	s.SetYieldToUser(scope, false)
	snap4, err := s.Observe(context.Background(), scope, "", false)
	if err != nil {
		t.Fatal(err)
	}
	receipt4, err := s.ExecuteAndObserve(context.Background(), scope, Action{
		Action:        "click",
		ObservationID: snap4.ObservationID,
		WindowID:      "one",
		X:             15,
		Y:             25,
	}, false, false)
	if err != nil || receipt4.DispatchTier != DispatchTierForeground || d.inputs != fgBefore+1 {
		t.Fatalf("expected immediate dispatch with yieldToUser=false: %+v err=%v", receipt4, err)
	}
}

func TestActiveGrantsAndExecutionModeValidation(t *testing.T) {
	s, _, scope := tieredFixture(t)
	if mode, err := ParseExecutionMode(" BACKGROUND "); err != nil || mode != ExecutionModeBackground {
		t.Fatalf("expected background mode, got %q %v", mode, err)
	}
	if _, err := ParseExecutionMode("stealth"); err == nil {
		t.Fatal("expected unknown execution mode to fail")
	}
	if err := s.SetExecutionMode(scope, "bogus"); err == nil {
		t.Fatal("expected SetExecutionMode to reject invalid mode")
	}
	active := s.ActiveGrants()
	if len(active) != 1 || active[0].Scope != scope || active[0].ExecutionMode != ExecutionModeAuto {
		t.Fatalf("unexpected ActiveGrants: %+v", active)
	}
	s.Revoke(scope)
	if len(s.ActiveGrants()) != 0 {
		t.Fatalf("expected empty ActiveGrants after revoke, got %+v", s.ActiveGrants())
	}
}
