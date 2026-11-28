package computer

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestDesktopCompoundTypeStaysOnObservedTarget(t *testing.T) {
	for _, phase := range []string{"after_click", "after_clear", "after_type"} {
		t.Run(phase, func(t *testing.T) {
			s, f, scope := desktopFixture(t)
			f.inspect = func(_ context.Context, snap Snapshot, _ string, _ bool) (Snapshot, error) {
				field := &snap.Elements[0]
				field.NativeID = "original-field"
				field.Focused = f.inputs > 0
				if f.inputs >= 3 {
					field.Value = "" // Clear legitimately changes the field's value.
				}
				if f.inputs >= 4 {
					field.Value = "new value"
				}
				switch {
				case phase == "after_click" && f.inputs >= 1:
					field.Focused = false
					snap.Elements[1].Focused = true
				case phase == "after_clear" && f.inputs >= 3:
					field.NativeID = "new-field-at-same-place"
				case phase == "after_type" && f.inputs >= 4:
					snap.Windows[0].Bounds.Width++
				}
				return snap, nil
			}
			a := observeAction(t, s, scope)
			a.Action, a.ElementID, a.Text, a.Key, a.Clear = "type", 1, "new value", "Enter", true
			receipt, err := s.ExecuteAndObserve(context.Background(), scope, a, false, false)
			want := map[string]int{"after_click": 1, "after_clear": 3, "after_type": 4}[phase]
			if err == nil || receipt.InputStatus != "uncertain" || f.inputs != want {
				t.Fatalf("expected partial input to stop at step %d; got %v, %+v after %d", want, err, receipt, f.inputs)
			}
		})
	}
}

func TestDesktopTypeWithExplicitOriginClicksFirst(t *testing.T) {
	s, f, scope := desktopFixture(t)
	a := observeAction(t, s, scope)
	a.Action, a.Text = "type", "hello"
	a.X, a.Y, a.PointProvided = 0, 0, true
	if err := s.Execute(context.Background(), scope, a); err != nil {
		t.Fatal(err)
	}
	if len(f.lastActions) != 2 || f.lastActions[0].Action != "click" || f.lastActions[0].X != 0 || f.lastActions[0].Y != 0 {
		t.Fatalf("explicit origin did not target the pointer: %+v", f.lastActions)
	}
}

func TestDesktopQueuedAutomaticInputRequiresCurrentConsent(t *testing.T) {
	s, f, scope := desktopFixture(t)
	a := observeAction(t, s, scope)
	s.SetAutoApprove(scope, true)
	s.SetAutoApprove(scope, false)
	receipt, err := s.ExecuteAndObserve(context.Background(), scope, a, false, true)
	if err == nil || !strings.Contains(err.Error(), "continuous_input_disabled") || receipt.InputStatus != "" || f.inputs != 0 {
		t.Fatalf("queued auto-input ran without continuous consent: %v, %+v, %d", err, receipt, f.inputs)
	}
	if err := s.Execute(context.Background(), scope, a); err != nil {
		t.Fatalf("manual approval should still be able to use the observation: %v", err)
	}
}

func TestDesktopDisablingContinuousInputCancelsInFlightAutomaticAction(t *testing.T) {
	s, f, scope := desktopFixture(t)
	a := observeAction(t, s, scope)
	s.SetAutoApprove(scope, true)
	f.wait = true
	f.entered = make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	finished := make(chan error, 1)
	go func() {
		_, err := s.ExecuteAndObserve(ctx, scope, a, false, true)
		finished <- err
	}()
	select {
	case <-f.entered:
	case <-ctx.Done():
		t.Fatal("input did not begin")
	}
	s.SetAutoApprove(scope, false)
	if err := <-finished; !errors.Is(err, context.Canceled) {
		t.Fatalf("auto-input was not canceled when consent was disabled: %v", err)
	}
	if grant := s.Current(scope); grant == nil || grant.Paused || grant.AutoApprove {
		t.Fatalf("disabling auto-input should preserve the manual grant: %+v", grant)
	}
}
