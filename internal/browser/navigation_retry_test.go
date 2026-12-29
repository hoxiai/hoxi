package browser

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestIsTransientNavigationCDPError(t *testing.T) {
	positives := []error{
		errors.New("Inspected target navigated or closed (-32000)"),
		errors.New("Execution context was destroyed. (-32000)"),
		errors.New("Cannot find context with specified id (-32000)"),
		errors.New("Frame with the given id was not found (-32000)"),
	}
	for _, err := range positives {
		if !isTransientNavigationCDPError(err) {
			t.Errorf("expected transient navigation error for %q", err)
		}
	}
	negatives := []error{
		nil,
		context.Canceled,
		context.DeadlineExceeded,
		errors.New("element not found"),
		errors.New("manual control is active"),
	}
	for _, err := range negatives {
		if isTransientNavigationCDPError(err) {
			t.Errorf("expected non-transient error for %v", err)
		}
	}
}

func TestRunWithTransientNavRetryReadOnlyRecoversOnceAndWrapsPersistentError(t *testing.T) {
	ctx := context.Background()
	noWait := func(context.Context) error { return nil }

	// 1. Strictly side-effect-free actions (snapshot, screenshot) retry once and succeed.
	for _, act := range []string{"snapshot", "screenshot"} {
		attempts := 0
		res, err := runWithTransientNavRetry(ctx, act, func() bool { return true }, noWait, func() (map[string]any, error) {
			attempts++
			if attempts == 1 {
				return nil, errors.New("Inspected target navigated or closed (-32000)")
			}
			return map[string]any{"ok": true, "action": act}, nil
		})
		if err != nil || attempts != 2 || res["ok"] != true {
			t.Fatalf("action %s: expected recovery on 2nd attempt, got attempts=%d res=%+v err=%v", act, attempts, res, err)
		}
	}

	// 2. Persistent transient error after retry returns recoverable actionConflictError (HTTP 409).
	attempts := 0
	_, err := runWithTransientNavRetry(ctx, "snapshot", func() bool { return true }, noWait, func() (map[string]any, error) {
		attempts++
		return nil, errors.New("Execution context was destroyed. (-32000)")
	})
	var conflictErr actionConflictError
	if attempts != 2 || !errors.As(err, &conflictErr) || !strings.Contains(strings.ToLower(err.Error()), "retry") {
		t.Fatalf("expected recoverable actionConflictError after 2 attempts, got attempts=%d err=%v", attempts, err)
	}

	// 3. Mutating or potentially side-effecting actions (click, type, navigate, evaluate) are NEVER retried.
	for _, mutAct := range []string{"click", "type", "navigate", "evaluate"} {
		mutAttempts := 0
		_, mutErr := runWithTransientNavRetry(ctx, mutAct, func() bool { return true }, noWait, func() (map[string]any, error) {
			mutAttempts++
			return nil, errors.New("Inspected target navigated or closed (-32000)")
		})
		if mutAttempts != 1 || mutErr == nil {
			t.Fatalf("action %s must not auto-retry, got attempts=%d err=%v", mutAct, mutAttempts, mutErr)
		}
	}

	// 4. Takeover / manual control aborts retry immediately.
	takeoverAttempts := 0
	_, tkErr := runWithTransientNavRetry(ctx, "snapshot", func() bool { return false }, noWait, func() (map[string]any, error) {
		takeoverAttempts++
		return nil, errors.New("Execution context was destroyed. (-32000)")
	})
	if takeoverAttempts != 1 || !errors.As(tkErr, &conflictErr) {
		t.Fatalf("expected abort without retry when allowRetry=false, got attempts=%d err=%v", takeoverAttempts, tkErr)
	}
}
