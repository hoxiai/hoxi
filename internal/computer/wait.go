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
	conditionOCRPollInterval  = 500 * time.Millisecond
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
	Kind  string `json:"kind"`
	Name  string `json:"name,omitempty"`
	Role  string `json:"role,omitempty"`
	Match string `json:"match,omitempty"` // "exact" (default) or "contains"
}

type WaitResult struct {
	*Snapshot
	WaitedMs        int64  `json:"waitedMs"`
	ConditionStatus string `json:"conditionStatus,omitempty"`
	Badge           string `json:"badge,omitempty"`
	PreviousBadge   string `json:"previousBadge,omitempty"`
}

func (c WaitCondition) Validate(window string) error {
	match := strings.ToLower(strings.TrimSpace(c.Match))
	if match != "" && match != "exact" && match != "contains" {
		return errors.New("invalid_wait_condition")
	}
	if c.Kind == "badge_changed" {
		if len(window) > 64 {
			return errors.New("invalid_wait_condition")
		}
		if c.Role == "" && len(c.Name) <= 32 {
			return nil
		}
		return errors.New("invalid_wait_condition")
	}
	if window == "" || len(window) > 64 {
		return errors.New("condition_requires_window_id")
	}
	switch c.Kind {
	case "element_present", "element_absent", "text_present", "text_absent":
		if strings.TrimSpace(c.Name) != "" && len(c.Name) <= 256 && len(c.Role) <= 80 {
			return nil
		}
	case "window_changed", "ui_stable":
		if c.Name == "" && c.Role == "" && match == "" {
			return nil
		}
	}
	return errors.New("invalid_wait_condition")
}

func (c WaitCondition) matchesBadge(initial, current string) bool {
	target := strings.TrimSpace(c.Name)
	if target == "" {
		return current != initial
	}
	if strings.EqualFold(strings.TrimSpace(c.Match), "contains") {
		return strings.Contains(strings.ToLower(current), strings.ToLower(target))
	}
	return current == target
}

func (c WaitCondition) matchesElement(elem Element) bool {
	if elem.Secure || elem.WindowBounds == nil {
		return false
	}
	if c.Role != "" && elem.Role != c.Role {
		return false
	}
	contains := strings.EqualFold(strings.TrimSpace(c.Match), "contains") ||
		c.Kind == "text_present" || c.Kind == "text_absent"
	if !contains {
		return elem.Name == c.Name
	}
	needle := strings.ToLower(strings.TrimSpace(c.Name))
	if needle == "" {
		return false
	}
	if strings.Contains(strings.ToLower(elem.Name), needle) {
		return true
	}
	if (c.Kind == "text_present" || c.Kind == "text_absent") && strings.Contains(strings.ToLower(elem.Value), needle) {
		return true
	}
	return false
}

func (c WaitCondition) matches(window string, snap Snapshot) bool {
	if c.Kind == "window_changed" {
		return snap.WindowID != window
	}
	for _, elem := range snap.Elements {
		if c.matchesElement(elem) {
			return c.Kind == "element_present" || c.Kind == "text_present"
		}
	}
	return (c.Kind == "element_absent" || c.Kind == "text_absent") && snap.ElementsComplete
}

// Wait performs no input and does not hold the desktop operation slot between
// samples. It is pinned to the grant that was active when the request started.
func (s *Service) Wait(ctx context.Context, scope Scope, window string, duration time.Duration, image bool, condition *WaitCondition) (WaitResult, error) {
	return s.WaitWithOptions(ctx, scope, window, duration, ObserveOptions{Image: image}, condition)
}

func waitBadgeLoop(
	ctx context.Context,
	bb BadgeBackend,
	targetApp App,
	duration time.Duration,
	badgeStep time.Duration,
	condition *WaitCondition,
) (status, initial, latest string, err error) {
	poll, done := context.WithTimeout(ctx, duration)
	defer done()
	initial = sanitizeAppBadge(bb.AppBadge(poll, targetApp))
	latest = initial
	firstCheck := strings.TrimSpace(condition.Name) != ""
	for poll.Err() == nil {
		var cur string
		if firstCheck {
			cur = initial
			firstCheck = false
		} else {
			if sleepContext(poll, badgeStep) != nil {
				break
			}
			cur = sanitizeAppBadge(bb.AppBadge(poll, targetApp))
			if poll.Err() != nil {
				break
			}
		}
		latest = cur
		if condition.matchesBadge(initial, cur) {
			return "matched", initial, cur, nil
		}
	}
	if cause := context.Cause(ctx); cause != nil {
		return "", initial, latest, cause
	}
	return "timed_out", initial, latest, nil
}

// WaitBadgeForApp monitors a resolved non-blocked app's read-only OS unread
// badge (e.g. macOS Dock AXStatusLabel) without taking screenshots, changing
// focus, or requiring a window-control grant.
func (s *Service) WaitBadgeForApp(ctx context.Context, app App, duration time.Duration, condition *WaitCondition) (WaitResult, error) {
	if duration <= 0 || duration > MaxWaitDuration {
		return WaitResult{}, errors.New("invalid_wait_seconds")
	}
	if condition == nil || condition.Kind != "badge_changed" {
		return WaitResult{}, errors.New("invalid_wait_condition")
	}
	if err := condition.Validate(""); err != nil {
		return WaitResult{}, err
	}
	if BlockedApp(app) {
		return WaitResult{}, errors.New("badge_monitoring_unsupported")
	}
	bb, ok := s.backend.(BadgeBackend)
	if !ok {
		return WaitResult{}, errors.New("badge_monitoring_unsupported")
	}
	s.mu.Lock()
	badgeStep := s.badgePollInterval
	s.mu.Unlock()
	if badgeStep <= 0 {
		badgeStep = defaultBadgePollInterval
	}
	started := time.Now()
	status, initial, latest, err := waitBadgeLoop(ctx, bb, app, duration, badgeStep, condition)
	if err != nil {
		return WaitResult{}, err
	}
	return WaitResult{
		WaitedMs:        max(int64(1), time.Since(started).Milliseconds()),
		ConditionStatus: status,
		Badge:           latest,
		PreviousBadge:   initial,
	}, nil
}

func (s *Service) WaitWithOptions(ctx context.Context, scope Scope, window string, duration time.Duration, opts ObserveOptions, condition *WaitCondition) (WaitResult, error) {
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
	targetApp := grant.App
	be := s.backendForGrant(grant)
	isolated := grant.VirtualDesktop
	badgeStep := s.badgePollInterval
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
	if condition != nil && condition.Kind == "badge_changed" {
		if isolated || BlockedApp(targetApp) {
			return WaitResult{}, errors.New("badge_monitoring_unsupported")
		}
		bb, ok := be.(BadgeBackend)
		if !ok {
			return WaitResult{}, errors.New("badge_monitoring_unsupported")
		}
		if badgeStep <= 0 {
			badgeStep = defaultBadgePollInterval
		}
		status, initial, latest, err := waitBadgeLoop(op, bb, targetApp, duration, badgeStep, condition)
		if err != nil {
			return WaitResult{}, err
		}
		s.mu.Lock()
		active := epoch.matches(s.grants[scope])
		s.mu.Unlock()
		if !active {
			return WaitResult{}, errors.New("app_permission_changed")
		}
		out := result(nil, status)
		out.Badge = latest
		out.PreviousBadge = initial
		if status == "matched" && opts.Image {
			if snap, sErr := s.observeWithOptions(op, scope, window, opts, &epoch, nil); sErr == nil {
				out.Snapshot = &snap
			}
		}
		return out, nil
	}
	if condition == nil {
		if err := sleepContext(op, duration); err != nil {
			return WaitResult{}, context.Cause(op)
		}
		snap, err := s.observeWithOptions(op, scope, window, opts, &epoch, nil)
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
	_, hasOCR := be.(OCRBackend)
	isTextCond := condition.Kind == "text_present" || condition.Kind == "text_absent"
	ocrPolling := false
	var prevFP string
	stableHits := 0
	match := func(snap Snapshot) bool {
		if condition.Kind == "ui_stable" {
			fp := snapshotAXFingerprint(snap)
			if fp != "" && fp == prevFP {
				stableHits++
				return stableHits >= 1
			}
			prevFP = fp
			stableHits = 0
			return false
		}
		if condition.Kind == "text_absent" && hasOCR && !ocrPolling && shouldAutoRunOCR(snap.Elements) {
			return false
		}
		return condition.matches(window, snap)
	}
	inspectWindow := window
	if condition.Kind == "window_changed" {
		inspectWindow = ""
	}
	pollOpts := ObserveOptions{Image: false}
	for poll.Err() == nil {
		record := match
		if opts.Image {
			record = func(Snapshot) bool { return false }
		}
		snap, err := s.observeWithOptions(poll, scope, inspectWindow, pollOpts, &epoch, record)
		if err == nil && isTextCond && hasOCR && !ocrPolling && shouldAutoRunOCR(snap.Elements) && snap.ObservationID == "" {
			ocrPolling = true
			ocrTrue := true
			pollOpts = ObserveOptions{Image: true, Annotate: false, OCR: &ocrTrue}
			ocrRecord := match
			if opts.Image {
				ocrRecord = func(Snapshot) bool { return false }
			}
			snap, err = s.observeWithOptions(poll, scope, inspectWindow, pollOpts, &epoch, ocrRecord)
		}
		if err == nil && opts.Image && match(snap) {
			// For ui_stable, accept the final screenshot snapshot unconditionally
			// after stability was reached.
			finalRecord := match
			if condition.Kind == "ui_stable" {
				finalRecord = func(Snapshot) bool { return true }
			}
			snap, err = s.observeWithOptions(poll, scope, inspectWindow, opts, &epoch, finalRecord)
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
			if !opts.Image {
				snap.Image = ""
			}
			return result(&snap, "matched"), nil
		}
		step := conditionPollStep(time.Since(started))
		if ocrPolling && step < conditionOCRPollInterval {
			step = conditionOCRPollInterval
		}
		if sleepContext(poll, step) != nil {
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
