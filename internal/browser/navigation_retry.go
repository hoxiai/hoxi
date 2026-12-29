package browser

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

var transientNavRetrySettleWait = 250 * time.Millisecond

// isTransientNavigationCDPError reports whether err is a transient CDP -32000
// execution/target-navigation error caused by the page navigating mid-probe.
func isTransientNavigationCDPError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, needle := range []string{
		"inspected target navigated or closed",
		"execution context was destroyed",
		"cannot find context with specified id",
		"frame with the given id was not found",
		"document was replaced",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

func isRetryableReadOnlyBrowserAction(action string) bool {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "snapshot", "screenshot", "evaluate":
		return true
	default:
		return false
	}
}

func wrapRecoverableNavigationError(action string, err error) error {
	if err == nil {
		return nil
	}
	return actionConflictError{
		msg: fmt.Sprintf("page navigated while executing %s (%v); wait for navigation to settle and retry this action", action, err),
	}
}

func (sc *scope) waitBriefNavigationSettle(ctx context.Context) error {
	if sc != nil && sc.tabID != "" {
		sc.clearSnapshotRefs(sc.tabID)
	}
	waitDur := transientNavRetrySettleWait
	if waitDur <= 0 {
		waitDur = 150 * time.Millisecond
	}
	deadline := time.Now().Add(waitDur)
	if sc != nil && sc.navigations != nil {
		if nav := sc.navigations[sc.tabID]; nav != nil {
			maxDeadline := time.Now().Add(400 * time.Millisecond)
			for {
				snap := nav.snapshot()
				if snap == nil || snap.Status != "loading" {
					break
				}
				if time.Now().After(maxDeadline) {
					break
				}
				t := time.NewTimer(40 * time.Millisecond)
				select {
				case <-t.C:
				case <-ctx.Done():
					t.Stop()
					return ctx.Err()
				}
			}
		}
	}
	rem := time.Until(deadline)
	if rem <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(rem)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// runWithTransientNavRetry executes fn once and, for read-only inspection
// actions (snapshot/screenshot/evaluate) hitting a transient CDP -32000
// navigation error, waits briefly for navigation to settle and retries once.
// If the retry still hits a transient navigation error, wraps it as a
// recoverable actionConflictError (HTTP 409) with explicit retry guidance.
func runWithTransientNavRetry(
	ctx context.Context,
	action string,
	allowRetry func() bool,
	waitSettle func(context.Context) error,
	fn func() (map[string]any, error),
) (map[string]any, error) {
	res, err := fn()
	if err == nil || !isRetryableReadOnlyBrowserAction(action) || !isTransientNavigationCDPError(err) {
		return res, err
	}
	if ctx.Err() != nil || (allowRetry != nil && !allowRetry()) {
		return nil, wrapRecoverableNavigationError(action, err)
	}
	if waitSettle != nil {
		if wErr := waitSettle(ctx); wErr != nil {
			return nil, wrapRecoverableNavigationError(action, err)
		}
	}
	if ctx.Err() != nil || (allowRetry != nil && !allowRetry()) {
		return nil, wrapRecoverableNavigationError(action, err)
	}
	res, retryErr := fn()
	if retryErr == nil {
		return res, nil
	}
	if isTransientNavigationCDPError(retryErr) {
		return nil, wrapRecoverableNavigationError(action, retryErr)
	}
	return nil, retryErr
}
