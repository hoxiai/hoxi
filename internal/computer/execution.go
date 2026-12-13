package computer

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// ExecutionMode controls how desktop input is delivered to the granted app.
type ExecutionMode string

const (
	// ExecutionModeAuto prefers non-intrusive background channels (semantic
	// accessibility actions, then background scroll on supported platforms) and
	// falls back to foreground input with user-idle yielding only when needed.
	ExecutionModeAuto ExecutionMode = "auto"

	// ExecutionModeBackground restricts input to non-intrusive background
	// channels (semantic accessibility actions + process-targeted events) and
	// never activates the target window or moves the physical mouse cursor.
	ExecutionModeBackground ExecutionMode = "background"

	// ExecutionModeForeground forces classic foreground activation and occlusion
	// verification, still respecting YieldToUser when enabled.
	ExecutionModeForeground ExecutionMode = "foreground"
)

// DispatchTier identifies which delivery channel actually executed an input.
const (
	DispatchTierSemantic   = "semantic"
	DispatchTierBackground = "background"
	DispatchTierForeground = "foreground"
)

const (
	defaultUserIdleThreshold    = 1500 * time.Millisecond
	defaultUserYieldTimeout     = 8 * time.Second
	defaultUserIdlePollInterval = 150 * time.Millisecond
	syntheticInputSlack         = 250 * time.Millisecond
)

var (
	// ErrSemanticUnsupported indicates the target control or action cannot be
	// executed atomically via Accessibility / UI Automation without side effects.
	ErrSemanticUnsupported = errors.New("semantic_action_unsupported")

	// ErrBackgroundUnsupported indicates the target control or action cannot be
	// delivered via process-targeted background events.
	ErrBackgroundUnsupported = errors.New("background_input_unsupported")

	// ErrUserActiveDeferred indicates the user remained actively typing or using
	// the mouse throughout the yield window, so foreground hijacking was skipped.
	ErrUserActiveDeferred = errors.New("user_active_foreground_deferred")
)

// SemanticBackend executes Accessibility / UI Automation semantic actions
// directly on a uniquely revalidated control without activating the window or
// moving the physical mouse cursor.
type SemanticBackend interface {
	SemanticInput(ctx context.Context, app App, window Window, element Element, action Action) error
}

// BackgroundBackend dispatches process-targeted synthetic events directly to
// the target app (for example macOS CGEventPostToPid) without raising the
// window or warping the user's physical cursor.
type BackgroundBackend interface {
	BackgroundInput(ctx context.Context, app App, window Window, element Element, action Action) error
}

// UserIdleBackend reports how long has elapsed since the last physical mouse
// or keyboard event so foreground fallbacks can yield while the user is active.
type UserIdleBackend interface {
	UserIdleDuration(ctx context.Context) (time.Duration, error)
}

// ParseExecutionMode validates and normalizes an execution mode string.
func ParseExecutionMode(raw string) (ExecutionMode, error) {
	switch ExecutionMode(strings.ToLower(strings.TrimSpace(raw))) {
	case ExecutionModeAuto:
		return ExecutionModeAuto, nil
	case ExecutionModeBackground:
		return ExecutionModeBackground, nil
	case ExecutionModeForeground:
		return ExecutionModeForeground, nil
	default:
		return "", errors.New("invalid_execution_mode")
	}
}

func (s *Service) SetExecutionMode(scope Scope, mode ExecutionMode) error {
	return s.SetExecutionModeForApp(scope, "", mode)
}

func (s *Service) SetExecutionModeForApp(scope Scope, appID string, mode ExecutionMode) error {
	normalized, err := ParseExecutionMode(string(mode))
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.backgroundOnly && normalized != ExecutionModeBackground {
		s.mu.Unlock()
		return errBackgroundOnly
	}
	grant := s.grants[scope]
	if grant == nil || appID != "" && grant.App.ID != appID {
		s.mu.Unlock()
		return errors.New("app_grant_changed_or_paused")
	}
	setModeLocked(grant, normalized)
	drain := normalized == ExecutionModeBackground && grant.InFlight
	s.mu.Unlock()
	if drain {
		s.drainForeground()
	}
	return nil
}

func (s *Service) SetYieldToUser(scope Scope, enabled bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if grant := s.grants[scope]; grant != nil {
		grant.YieldToUser = enabled
	}
}

// ActiveGrants returns a deterministically ordered snapshot of all currently
// granted desktop apps across sessions for the global desktop status indicator.
func (s *Service) ActiveGrants() []Grant {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Grant, 0, len(s.grants))
	for _, grant := range s.grants {
		if grant != nil {
			out = append(out, grant.Grant)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Scope.SessionID != out[j].Scope.SessionID {
			return out[i].Scope.SessionID < out[j].Scope.SessionID
		}
		return out[i].App.ID < out[j].App.ID
	})
	return out
}

func isPreDispatchRefusal(err error) bool {
	if err == nil {
		return false
	}
	switch err.Error() {
	case "secure_field_requires_manual_input",
		"element_disabled",
		"element_changed_requires_observation",
		"target_window_not_focused",
		"window_resized_or_closed",
		"unsupported_key":
		return true
	default:
		return false
	}
}

func isSemanticCandidate(a Action, element Element) bool {
	if a.ElementID <= 0 || element.Secure || element.Disabled {
		return false
	}
	switch a.Action {
	case "click":
		return (a.Button == "" || a.Button == "left") && a.ClickCount <= 1
	case "type":
		if strings.ContainsAny(a.Text, "\r\n") {
			return false
		}
		if a.Key != "" && a.Key != "Enter" {
			return false
		}
		return a.Clear || element.Value == ""
	default:
		return false
	}
}

func (s *Service) dispatchAction(
	op context.Context,
	scope Scope,
	epoch grantEpoch,
	target App,
	window Window,
	a Action,
	element Element,
	mode ExecutionMode,
	yieldToUser bool,
	markUncertain func(),
) (string, string, error) {
	if mode == "" {
		mode = ExecutionModeAuto
	}
	switch mode {
	case ExecutionModeBackground:
		return s.dispatchBackgroundOnly(op, target, window, a, element, markUncertain)
	case ExecutionModeForeground:
		return s.dispatchForeground(op, scope, epoch, target, window, a, element, yieldToUser, "", markUncertain)
	default:
		return s.dispatchAuto(op, scope, epoch, target, window, a, element, yieldToUser, markUncertain)
	}
}

func (s *Service) dispatchBackgroundOnly(
	op context.Context,
	target App,
	window Window,
	a Action,
	element Element,
	markUncertain func(),
) (string, string, error) {
	if a.Action == "focus" || a.Action == "drag" || a.Action == "move" {
		return "", "", errBackgroundActionUnsupported
	}
	if isSemanticCandidate(a, element) {
		if sem, ok := s.backend.(SemanticBackend); ok {
			err := sem.SemanticInput(op, target, window, element, a)
			if err == nil {
				return DispatchTierSemantic, "", nil
			}
			if !errors.Is(err, ErrSemanticUnsupported) {
				if !isPreDispatchRefusal(err) {
					markUncertain()
				}
				return "", "", fmt.Errorf("computer_input: %w", err)
			}
		}
	}
	bg, ok := s.backend.(BackgroundBackend)
	if !ok {
		return "", "", errBackgroundRequiresForeground
	}
	err := bg.BackgroundInput(op, target, window, element, a)
	if err == nil {
		return DispatchTierBackground, "", nil
	}
	if errors.Is(err, ErrBackgroundUnsupported) {
		return "", "", errBackgroundRequiresForeground
	}
	if !isPreDispatchRefusal(err) {
		markUncertain()
	}
	return "", "", fmt.Errorf("computer_input: %w", err)
}

func (s *Service) dispatchAuto(
	op context.Context,
	scope Scope,
	epoch grantEpoch,
	target App,
	window Window,
	a Action,
	element Element,
	yieldToUser bool,
	markUncertain func(),
) (string, string, error) {
	var fallbackReason string
	if isSemanticCandidate(a, element) {
		if sem, ok := s.backend.(SemanticBackend); ok {
			err := sem.SemanticInput(op, target, window, element, a)
			if err == nil {
				return DispatchTierSemantic, "", nil
			}
			if errors.Is(err, ErrSemanticUnsupported) {
				fallbackReason = "semantic_action_unsupported"
			} else {
				if !isPreDispatchRefusal(err) {
					markUncertain()
				}
				return "", "", fmt.Errorf("computer_input: %w", err)
			}
		}
	}
	if a.Action == "scroll" {
		if bg, ok := s.backend.(BackgroundBackend); ok {
			err := bg.BackgroundInput(op, target, window, element, a)
			if err == nil {
				return DispatchTierBackground, fallbackReason, nil
			}
			if errors.Is(err, ErrBackgroundUnsupported) {
				fallbackReason = "background_scroll_unsupported"
			} else {
				if !isPreDispatchRefusal(err) {
					markUncertain()
				}
				return "", "", fmt.Errorf("computer_input: %w", err)
			}
		}
	}
	return s.dispatchForeground(op, scope, epoch, target, window, a, element, yieldToUser, fallbackReason, markUncertain)
}

func (s *Service) dispatchForeground(
	op context.Context,
	scope Scope,
	epoch grantEpoch,
	target App,
	window Window,
	a Action,
	element Element,
	yieldToUser bool,
	fallbackReason string,
	markUncertain func(),
) (string, string, error) {
	if yieldToUser {
		if err := s.waitForUserIdle(op, scope, epoch); err != nil {
			return "", fallbackReason, err
		}
	}
	// Check again after the idle wait, not just when the operation began.
	s.foregroundMu.Lock()
	defer s.foregroundMu.Unlock()
	s.mu.Lock()
	grant := s.grants[scope]
	allowed := epoch.matches(grant) && !s.backgroundOnly && grant.ExecutionMode != ExecutionModeBackground
	s.mu.Unlock()
	if !allowed || op.Err() != nil {
		return "", fallbackReason, context.Canceled
	}
	markUncertain()
	err := s.sendInput(op, target, window, a, element)
	s.recordSyntheticForeground()
	if err != nil {
		return "", fallbackReason, err
	}
	return DispatchTierForeground, fallbackReason, nil
}

func (s *Service) recordSyntheticForeground() {
	s.mu.Lock()
	s.lastSyntheticForegroundAt = s.now()
	s.mu.Unlock()
}

func (s *Service) setGrantYielding(scope Scope, epoch grantEpoch, yielding bool) {
	s.mu.Lock()
	if grant := s.grants[scope]; epoch.matches(grant) {
		grant.YieldingToUser = yielding
	}
	s.mu.Unlock()
}

// waitForUserIdle politely pauses foreground input while the user is actively
// typing or moving the mouse. Events generated by Hoxi's own previous synthetic
// foreground action are excluded so consecutive AI actions do not stall on
// themselves.
func (s *Service) waitForUserIdle(op context.Context, scope Scope, epoch grantEpoch) error {
	idleBackend, ok := s.backend.(UserIdleBackend)
	if !ok {
		return nil
	}
	threshold := s.userIdleThreshold
	if threshold <= 0 {
		threshold = defaultUserIdleThreshold
	}
	timeout := s.userYieldTimeout
	if timeout <= 0 {
		timeout = defaultUserYieldTimeout
	}
	poll := s.userIdlePollInterval
	if poll <= 0 {
		poll = defaultUserIdlePollInterval
	}
	deadline := s.now().Add(timeout)
	yielding := false
	defer func() {
		if yielding {
			s.setGrantYielding(scope, epoch, false)
		}
	}()
	for {
		if err := op.Err(); err != nil {
			return err
		}
		idle, err := idleBackend.UserIdleDuration(op)
		if err != nil || idle >= threshold {
			return nil
		}
		now := s.now()
		s.mu.Lock()
		lastSynthetic := s.lastSyntheticForegroundAt
		s.mu.Unlock()
		if !lastSynthetic.IsZero() {
			lastInputAt := now.Add(-idle)
			if !lastInputAt.After(lastSynthetic.Add(syntheticInputSlack)) {
				// The most recent OS input event is at or before Hoxi's own
				// foreground dispatch, not a fresh human interruption.
				return nil
			}
		}
		if !yielding {
			yielding = true
			s.setGrantYielding(scope, epoch, true)
		}
		if !now.Before(deadline) {
			return ErrUserActiveDeferred
		}
		waitStep := poll
		if remain := deadline.Sub(now); remain < waitStep {
			waitStep = remain
		}
		if err := sleepContext(op, waitStep); err != nil {
			return err
		}
	}
}

func (s *Service) sendInput(op context.Context, target App, window Window, a Action, element Element) error {
	verifyFocus := func(valueMayChange bool) error {
		if a.Action != "type" || a.ElementID == 0 {
			return op.Err()
		}
		snapshot, err := s.backend.Inspect(op, target, window.ID, false)
		if err != nil {
			return err
		}
		if err := validateTypeFocus(snapshot, window, element, valueMayChange); err != nil {
			return err
		}
		return op.Err()
	}
	if a.Action == "type" && (a.ElementID > 0 || a.PointProvided || a.X > 0 || a.Y > 0) {
		clickAction := Action{
			Action:        "click",
			ObservationID: a.ObservationID,
			WindowID:      a.WindowID,
			X:             a.X,
			Y:             a.Y,
			Button:        "left",
			ClickCount:    1,
		}
		if err := s.backend.Input(op, target, window, clickAction); err != nil {
			return fmt.Errorf("computer_input: %w", err)
		}
		if err := sleepContext(op, s.stepDelay); err != nil {
			return err
		}
	}
	if a.Action == "type" && a.Clear {
		for _, chord := range []string{selectAllChord(), "Backspace"} {
			if err := verifyFocus(false); err != nil {
				return err
			}
			clearAction := Action{
				Action:        "key",
				ObservationID: a.ObservationID,
				WindowID:      a.WindowID,
				Key:           chord,
			}
			if err := s.backend.Input(op, target, window, clearAction); err != nil {
				return fmt.Errorf("computer_input: %w", err)
			}
			if err := sleepContext(op, s.stepDelay); err != nil {
				return err
			}
		}
	}
	if err := verifyFocus(a.Clear); err != nil {
		return err
	}
	if a.Action == "type" && a.Key != "" {
		typeAction := a
		typeAction.Key = ""
		typeAction.Clear = false
		if err := s.backend.Input(op, target, window, typeAction); err != nil {
			return fmt.Errorf("computer_input: %w", err)
		}
		if err := sleepContext(op, s.stepDelay); err != nil {
			return err
		}
		if err := verifyFocus(true); err != nil {
			return err
		}
		keyAction := Action{
			Action:        "key",
			ObservationID: a.ObservationID,
			WindowID:      a.WindowID,
			Key:           a.Key,
		}
		if err := s.backend.Input(op, target, window, keyAction); err != nil {
			return fmt.Errorf("computer_input: %w", err)
		}
	} else {
		if a.Action == "type" {
			a.Clear = false
		}
		if err := s.backend.Input(op, target, window, a); err != nil {
			return fmt.Errorf("computer_input: %w", err)
		}
	}
	return nil
}
