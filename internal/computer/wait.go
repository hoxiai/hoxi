package computer

import (
	"context"
	"errors"
	"strings"
	"time"
)

const (
	conditionFastPollInterval = 150 * time.Millisecond
	conditionSlowPollInterval = 350 * time.Millisecond
	conditionFastPollWindow   = 2 * time.Second
)

func conditionPollStep(elapsed time.Duration) time.Duration {
	if elapsed < conditionFastPollWindow {
		return conditionFastPollInterval
	}
	return conditionSlowPollInterval
}

// WaitCondition describes a visible UI postcondition, not a business receipt.
type WaitCondition struct {
	Kind string `json:"kind"`
	Name string `json:"name,omitempty"`
	Role string `json:"role,omitempty"`
}

type WaitResult struct {
	*Snapshot
	WaitedMs        int64  `json:"waitedMs"`
	ConditionStatus string `json:"conditionStatus,omitempty"`
}

func (c WaitCondition) Validate(window string) error {
	if window == "" || len(window) > 64 {
		return errors.New("condition_requires_window_id")
	}
	switch c.Kind {
	case "element_present", "element_absent":
		if strings.TrimSpace(c.Name) != "" && len(c.Name) <= 256 && len(c.Role) <= 80 {
			return nil
		}
	case "window_changed":
		if c.Name == "" && c.Role == "" {
			return nil
		}
	}
	return errors.New("invalid_wait_condition")
}

func (c WaitCondition) matches(window string, snap Snapshot) bool {
	if c.Kind == "window_changed" {
		return snap.WindowID != window
	}
	for _, elem := range snap.Elements {
		if !elem.Secure && elem.WindowBounds != nil && elem.Name == c.Name && (c.Role == "" || elem.Role == c.Role) {
			return c.Kind == "element_present"
		}
	}
	return c.Kind == "element_absent" && snap.ElementsComplete
}

// Wait performs no input and does not hold the desktop operation slot between
// samples. It is pinned to the grant that was active when the request started.
func (s *Service) Wait(ctx context.Context, scope Scope, window string, duration time.Duration, image bool, condition *WaitCondition) (WaitResult, error) {
	if duration <= 0 || duration > MaxWaitDuration {
		return WaitResult{}, errors.New("invalid_wait_seconds")
	}
	if condition != nil {
		if err := condition.Validate(window); err != nil {
			return WaitResult{}, err
		}
	}
	s.mu.Lock()
	grant := s.grants[scope]
	if grant == nil || grant.Paused {
		s.mu.Unlock()
		return WaitResult{}, errors.New("app_permission_required_or_paused")
	}
	epoch, stateCh := grantEpoch{grant, grant.generation}, grant.stateCh
	s.mu.Unlock()

	op, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	go func() {
		select {
		case <-op.Done():
		case <-stateCh:
			cancel(errors.New("app_permission_changed"))
		}
	}()

	started := time.Now()
	result := func(snapshot *Snapshot, status string) WaitResult {
		return WaitResult{Snapshot: snapshot, WaitedMs: max(int64(1), time.Since(started).Milliseconds()), ConditionStatus: status}
	}
	if condition == nil {
		if err := sleepContext(op, duration); err != nil {
			return WaitResult{}, context.Cause(op)
		}
		snap, err := s.observe(op, scope, window, image, &epoch, nil)
		if err != nil {
			if cause := context.Cause(op); cause != nil {
				err = cause
			}
			return WaitResult{}, err
		}
		return result(&snap, ""), nil
	}

	poll, done := context.WithTimeout(op, duration)
	defer done()
	match := func(snap Snapshot) bool { return condition.matches(window, snap) }
	inspectWindow := window
	if condition.Kind == "window_changed" {
		inspectWindow = ""
	}
	for poll.Err() == nil {
		record := match
		if image {
			record = func(Snapshot) bool { return false }
		}
		snap, err := s.observe(poll, scope, inspectWindow, false, &epoch, record)
		if err == nil && image && match(snap) {
			snap, err = s.observe(poll, scope, inspectWindow, true, &epoch, match)
		}
		if err != nil {
			if poll.Err() != nil {
				break
			}
			// The old window can close before the app creates the next one.
			if condition.Kind != "window_changed" || !errors.Is(err, errNoVisibleTargetWindow) {
				return WaitResult{}, err
			}
		} else if snap.ObservationID != "" {
			return result(&snap, "matched"), nil
		}
		if sleepContext(poll, conditionPollStep(time.Since(started))) != nil {
			break
		}
	}
	if cause := context.Cause(op); cause != nil {
		return WaitResult{}, cause
	}
	s.mu.Lock()
	active := epoch.matches(s.grants[scope])
	s.mu.Unlock()
	if !active {
		return WaitResult{}, errors.New("app_permission_changed")
	}
	return result(nil, "timed_out"), nil
}
