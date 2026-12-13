package computer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestBackgroundOnlyInterruptsPendingForeground(t *testing.T) {
	for _, global := range []bool{false, true} {
		s, d, scope := tieredFixture(t)
		t.Setenv("HOXI_HOME", t.TempDir())
		// Tighten the rule while the idle probe is in progress. Returning
		// idle must not let the old auto decision reach the input backend.
		d.idleFn = func() time.Duration {
			var err error
			if global {
				err = s.SetBackgroundOnly(true)
			} else {
				err = s.SetExecutionMode(scope, ExecutionModeBackground)
			}
			if err != nil {
				t.Fatal(err)
			}
			return time.Hour
		}
		a := observeAction(t, s, scope)
		receipt, err := s.ExecuteAndObserve(context.Background(), scope, a, false, false)
		if !errors.Is(err, context.Canceled) || receipt.InputStatus != "" || d.inputs != 0 || s.Current(scope).InFlight {
			t.Fatalf("global=%v receipt=%+v err=%v inputs=%d", global, receipt, err, d.inputs)
		}
		d.idleFn = func() time.Duration { t.Fatal("strict background must not wait for user idle"); return 0 }
		a = observeAction(t, s, scope)
		a.Action = "drag"
		if err := s.Execute(context.Background(), scope, a); !errors.Is(err, errBackgroundActionUnsupported) || s.Current(scope).BlockedAction != "drag" {
			t.Fatal("missing refusal notice", err)
		}
		receipt, err = s.ExecuteAndObserve(context.Background(), scope, observeAction(t, s, scope), false, false)
		if err != nil || receipt.DispatchTier != DispatchTierBackground || d.inputs != 0 || s.Current(scope).BlockedAction != "" {
			t.Fatal("next independent background action should succeed", receipt, err)
		}
	}
}

type blockingForeground struct {
	*fakeDesktop
	started, canceled, release chan struct{}
}

func (d *blockingForeground) Input(ctx context.Context, _ App, _ Window, _ Action) error {
	close(d.started)
	<-ctx.Done()
	close(d.canceled)
	<-d.release
	return ctx.Err()
}

func TestBackgroundOnlyDrainsNativeDispatchBeforeSuccess(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	s, f, scope := desktopFixture(t)
	d := &blockingForeground{f, make(chan struct{}), make(chan struct{}), make(chan struct{})}
	s.backend = d
	a := observeAction(t, s, scope)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Execute(ctx, scope, a) }()
	select {
	case <-d.started:
	case <-ctx.Done():
		t.Fatal("foreground input not started")
	}
	locked := make(chan error, 1)
	go func() { locked <- s.SetBackgroundOnly(true) }()
	select {
	case <-d.canceled:
	case <-ctx.Done():
		t.Error("policy failed to cancel active input")
	}
	select {
	case <-locked:
		close(d.release)
		t.Fatal("policy returned before native call stopped")
	case <-time.After(20 * time.Millisecond):
	}
	close(d.release)
	if err := <-locked; err != nil || !errors.Is(<-done, context.Canceled) {
		t.Fatal("failed to drain foreground input", err)
	}
}

func TestBackgroundOnlyPersistsRestrictionNotConsent(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	s, d, scope := tieredFixture(t)
	s.SetAutoApprove(scope, true)
	if err := s.SetBackgroundOnly(true); err != nil {
		t.Fatal(err)
	}
	if !New().backgroundOnly || len(New().ActiveGrants()) != 0 {
		t.Fatal("only the restriction should survive restart")
	}
	if err := s.SetExecutionMode(scope, ExecutionModeAuto); !errors.Is(err, errBackgroundOnly) {
		t.Fatal("global restriction bypassed", err)
	}
	s.Stop()
	if _, err := s.AuthorizeWithOptions(context.Background(), scope, d.app.ID, s.AuthorizationVersion(), GrantOptions{Mode: ExecutionModeForeground}); !errors.Is(err, errBackgroundOnly) || s.Current(scope) != nil {
		t.Fatal("published an invalid foreground grant", err)
	}
	g, err := s.AuthorizeConfirmed(context.Background(), scope, d.app.ID, s.AuthorizationVersion())
	if err != nil || g.ExecutionMode != ExecutionModeBackground || g.AutoApprove {
		t.Fatal("new grant did not honor restriction", g, err)
	}
	if err := s.SetBackgroundOnly(false); err != nil || New().backgroundOnly || s.Current(scope).ExecutionMode != ExecutionModeBackground {
		t.Fatal("disabling should not promote a live grant", err)
	}
	d.app.ID = "second"
	g, err = s.Authorize(context.Background(), scope, d.app.ID)
	if err != nil || g.ExecutionMode != ExecutionModeBackground {
		t.Fatal("app switch lost restriction", g, err)
	}
	if err := s.SetExecutionModeForApp(scope, "target", ExecutionModeForeground); err == nil || s.Current(scope).ExecutionMode != ExecutionModeBackground {
		t.Fatal("stale mode request updated another app")
	}
}

func TestBackgroundOnlyPersistenceFailureDoesNotRelaxPolicy(t *testing.T) {
	home := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(home, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOXI_HOME", home)
	s, _, scope := tieredFixture(t)
	if err := s.SetBackgroundOnly(true); err == nil || s.Current(scope).ExecutionMode != ExecutionModeBackground || !New().backgroundOnly {
		t.Fatal("must fail closed on inaccessible settings", err)
	}
	if err := s.SetBackgroundOnly(false); err == nil || !s.backgroundOnly {
		t.Fatal("must not disable background-only when settings home is inaccessible", err)
	}
}
