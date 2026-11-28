package computer

import (
	"context"
	"errors"
	"testing"
	"time"
)

type processOnlyDesktop struct{ *fakeDesktop }

func (d processOnlyDesktop) Apps(context.Context) ([]App, error) { return nil, nil }
func (d processOnlyDesktop) appForPID(_ context.Context, pid int) (App, error) {
	if d.app.PID != pid {
		return App{}, errors.New("process not found")
	}
	return d.app, nil
}

func TestDesktopRevalidatesElementInObservedWindow(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*Snapshot)
		want string
	}{
		{"renamed", func(s *Snapshot) { s.Elements[1].Name = "Different target" }, "element_changed_requires_observation"},
		{"moved in same size window", func(s *Snapshot) { s.Elements[1].Bounds.X += 10 }, "element_changed_requires_observation"},
		{"replaced at same coordinates", func(s *Snapshot) { s.Elements[1].NativeID = "replacement" }, "element_changed_requires_observation"},
		{"removed", func(s *Snapshot) { s.Elements = s.Elements[:1] }, "element_changed_requires_observation"},
		{"newly disabled", func(s *Snapshot) { s.Elements[1].Disabled = true }, "element_changed_requires_observation"},
		{"ambiguous", func(s *Snapshot) { s.Elements = append(s.Elements, s.Elements[1]) }, "element_changed_requires_observation"},
		{"backend picked a different window", func(s *Snapshot) { s.WindowID = "two" }, "window_resized_or_closed"},
		{"same control after rank and window origin change", func(s *Snapshot) {
			s.Windows[0].Bounds.X += 300
			s.Elements[1].Bounds.X += 300
			s.Elements[1].ID = 1
			s.Elements[0].ID = 2
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, scope := desktopFixture(t)
			f.inspect = func(_ context.Context, snap Snapshot, _ string, _ bool) (Snapshot, error) {
				snap.Windows = append(snap.Windows, Window{ID: "two", Bounds: snap.Windows[0].Bounds})
				return snap, nil
			}
			snap, err := s.Observe(context.Background(), scope, "one", false)
			if err != nil || snap.Elements[1].WindowID != "one" || snap.Elements[1].NativeID != "" {
				t.Fatalf("unexpected observation %v: %+v", err, snap)
			}
			a := Action{Action: "click", ObservationID: snap.ObservationID, WindowID: "two", ElementID: 2}
			if err := s.Execute(context.Background(), scope, a); err == nil || err.Error() != "window_not_in_observation" {
				t.Fatalf("observation accepted another window: %v", err)
			}
			firstInspect := f.inspect
			f.inspect = func(ctx context.Context, snap Snapshot, window string, image bool) (Snapshot, error) {
				snap, _ = firstInspect(ctx, snap, window, image)
				tc.edit(&snap)
				return snap, nil
			}
			a.WindowID = "one"
			err = s.Execute(context.Background(), scope, a)
			if tc.want != "" {
				if err == nil || err.Error() != tc.want || f.inputs != 0 {
					t.Fatalf("wanted %s without dispatch, got %v after %d dispatches", tc.want, err, f.inputs)
				}
				return
			}
			if err != nil || f.inputs != 1 || f.lastActions[0].X != 150 || f.lastActions[0].Y != 120 {
				t.Fatalf("expected click on revalidated element: %v, %+v", err, f.lastActions)
			}
		})
	}
}

func TestDesktopReceiptNeverObservesReplacementGrant(t *testing.T) {
	s, f, scope := desktopFixture(t)
	a := observeAction(t, s, scope)
	f.inspect = func(_ context.Context, snapshot Snapshot, _ string, _ bool) (Snapshot, error) {
		if f.inputs > 0 {
			s.Revoke(scope)
			if _, err := s.Authorize(context.Background(), scope, "target"); err != nil {
				t.Fatal(err)
			}
		}
		return snapshot, nil
	}
	result, err := s.ExecuteAndObserve(context.Background(), scope, a, false, false)
	if err != nil || result.InputStatus != "dispatched" || result.ObservationStatus != "unavailable" || result.Snapshot != nil || result.ObservationError == "" {
		t.Fatalf("expected separate dispatch and observation result: %+v, %v", result, err)
	}
	if f.inputs != 1 {
		t.Fatalf("input unexpectedly sent %d times", f.inputs)
	}
}

func TestDesktopWaitForCondition(t *testing.T) {
	t.Run("appearance returns matching snapshot without storing intermediate ones", func(t *testing.T) {
		s, f, scope := desktopFixture(t)
		var reads int
		f.inspect = func(_ context.Context, snap Snapshot, _ string, _ bool) (Snapshot, error) {
			reads++
			if reads == 1 {
				snap.Elements = snap.Elements[:1]
			}
			return snap, nil
		}
		result, err := s.Wait(context.Background(), scope, "one", 3*time.Second, true, &WaitCondition{Kind: "element_present", Name: "Submit", Role: "AXButton"})
		if err != nil || result.ConditionStatus != "matched" || result.Snapshot == nil || result.Image == "" || result.ObservationID == "" {
			t.Fatalf("unexpected wait result: %+v %v", result, err)
		}
		if reads != 3 || f.inputs != 0 || len(s.grants[scope].observations) != 1 {
			t.Fatal("wait generated input or retained intermediate samples")
		}
	})
	t.Run("truncated tree cannot prove disappearance", func(t *testing.T) {
		s, f, scope := desktopFixture(t)
		complete := false
		f.inspect = func(_ context.Context, snap Snapshot, _ string, _ bool) (Snapshot, error) {
			snap.Elements = snap.Elements[:1]
			snap.ElementsComplete = complete
			return snap, nil
		}
		c := &WaitCondition{Kind: "element_absent", Name: "Submit"}
		timeout, err := s.Wait(context.Background(), scope, "one", 50*time.Millisecond, false, c)
		if err != nil || timeout.ConditionStatus != "timed_out" || timeout.Snapshot != nil || len(s.grants[scope].observations) != 0 {
			t.Fatalf("unknown presence was treated as successful absence: %+v %v", timeout, err)
		}
		complete = true
		match, err := s.Wait(context.Background(), scope, "one", time.Second, false, c)
		if err != nil || match.ConditionStatus != "matched" || match.Snapshot == nil {
			t.Fatalf("complete tree did not verify absence: %+v %v", match, err)
		}
	})
	t.Run("new window is observed with its own identity", func(t *testing.T) {
		s, f, scope := desktopFixture(t)
		s.backend = processOnlyDesktop{f} // Windows picker has no row during the gap.
		var reads int
		f.inspect = func(_ context.Context, snap Snapshot, window string, _ bool) (Snapshot, error) {
			if window != "" {
				return Snapshot{}, errors.New("poll did not select top window")
			}
			reads++
			if reads == 1 {
				return Snapshot{}, errNoVisibleTargetWindow
			}
			snap.Windows[0].ID = "new"
			snap.WindowID = "new"
			return snap, nil
		}
		result, err := s.Wait(context.Background(), scope, "one", 3*time.Second, false, &WaitCondition{Kind: "window_changed"})
		if err != nil || result.ConditionStatus != "matched" || result.Snapshot == nil || result.WindowID != "new" {
			t.Fatalf("unexpected window wait: %+v %v", result, err)
		}
	})
	t.Run("revocation cancels an in-flight sample", func(t *testing.T) {
		s, f, scope := desktopFixture(t)
		started := make(chan struct{})
		f.inspect = func(ctx context.Context, _ Snapshot, _ string, _ bool) (Snapshot, error) {
			close(started)
			<-ctx.Done()
			return Snapshot{}, ctx.Err()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		finished := make(chan error, 1)
		go func() {
			_, err := s.Wait(ctx, scope, "one", 5*time.Second, false, &WaitCondition{Kind: "element_present", Name: "Submit"})
			finished <- err
		}()
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("sampling never started")
		}
		s.Revoke(scope)
		if err := <-finished; err == nil || err.Error() != "app_permission_changed" {
			t.Fatalf("expected canceled read, got %v", err)
		}
	})
}
