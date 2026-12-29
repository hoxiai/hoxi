package computer

import (
	"context"
	"errors"
	"fmt"
	"runtime"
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
	defaultUserIdleThreshold    = 750 * time.Millisecond
	defaultUserYieldTimeout     = 6 * time.Second
	defaultUserIdlePollInterval = 120 * time.Millisecond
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
	return s.SetExecutionModeForGrant(scope, GrantTarget{AppID: appID}, mode)
}

func (s *Service) SetExecutionModeForGrant(scope Scope, target GrantTarget, mode ExecutionMode) error {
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
	if !target.matches(grant) {
		s.mu.Unlock()
		return errors.New("app_grant_changed_or_paused")
	}
	if grant.VirtualDesktop {
		s.mu.Unlock()
		if normalized == ExecutionModeBackground {
			return nil
		}
		return errors.New("virtual_desktop_always_isolated")
	}
	setModeLocked(grant, normalized)
	drain := normalized == ExecutionModeBackground && grant.InFlight
	s.mu.Unlock()
	if drain {
		s.drainForeground()
	}
	s.notifyStateChanged()
	return nil
}

func (s *Service) SetYieldToUser(scope Scope, enabled bool) {
	s.SetYieldForGrant(scope, GrantTarget{}, enabled)
}

func (s *Service) SetYieldForGrant(scope Scope, target GrantTarget, enabled bool) bool {
	s.mu.Lock()
	grant := s.grants[scope]
	if !target.matches(grant) {
		s.mu.Unlock()
		return false
	}
	grant.YieldToUser = enabled
	s.mu.Unlock()
	s.notifyStateChanged()
	return true
}

// ActiveGrants returns a deterministically ordered snapshot of all currently
// granted desktop apps across sessions for the global desktop status indicator.
func (s *Service) ActiveGrants() []Grant {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Grant, 0, len(s.grants))
	for _, grant := range s.grants {
		if grant != nil {
			g := grant.Grant
			g.KillSwitchArmed = s.killSwitchArmed
			out = append(out, g)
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

func (s *Service) Execute(ctx context.Context, scope Scope, a Action) error {
	return s.execute(ctx, scope, a, ObserveOptions{}, false, nil)
}

// InputReceipt separates OS dispatch from the next read. Neither proves that
// the application accepted the input or achieved the user's goal.
type InputReceipt struct {
	InputStatus       string           `json:"inputStatus"`
	DispatchTier      string           `json:"dispatchTier,omitempty"`
	FallbackReason    string           `json:"fallbackReason,omitempty"`
	Changed           *bool            `json:"changed,omitempty"`
	Diff              *ObservationDiff `json:"diff,omitempty"`
	ObservationStatus string           `json:"observationStatus"`
	ObservationError  string           `json:"observationError,omitempty"`
	Snapshot          *Snapshot        `json:"-"`
}

func (s *Service) ExecuteAndObserve(ctx context.Context, scope Scope, a Action, image, requiresAutoApprove bool) (InputReceipt, error) {
	return s.ExecuteAndObserveWithOptions(ctx, scope, a, ObserveOptions{Image: image}, requiresAutoApprove)
}

func (s *Service) ExecuteAndObserveWithOptions(ctx context.Context, scope Scope, a Action, opts ObserveOptions, requiresAutoApprove bool) (InputReceipt, error) {
	var receipt InputReceipt
	err := s.execute(ctx, scope, a, opts, requiresAutoApprove, &receipt)
	return receipt, err
}

func (s *Service) execute(ctx context.Context, scope Scope, a Action, opts ObserveOptions, requiresAutoApprove bool, receipt *InputReceipt) error {
	if err := ValidateAction(a); err != nil {
		return err
	}
	select {
	case s.operation <- struct{}{}:
		defer func() { <-s.operation }()
	case <-ctx.Done():
		return ctx.Err()
	}
	s.mu.Lock()
	grant := s.grants[scope]
	if grant == nil || grant.Paused {
		s.mu.Unlock()
		return errors.New("observation_expired_or_permission_changed")
	}
	if requiresAutoApprove && !grant.AutoApprove {
		s.mu.Unlock()
		return errors.New("continuous_input_disabled")
	}
	observation, ok := grant.observations[a.ObservationID]
	if !ok || s.now().Sub(observation.at) > 5*time.Minute {
		s.mu.Unlock()
		return errors.New("observation_expired_or_permission_changed")
	}
	window := observation.window
	if window.ID != a.WindowID {
		s.mu.Unlock()
		return errors.New("window_not_in_observation")
	}
	beforeImgDigest := observation.imageDigest
	op, cancel := context.WithCancel(ctx)
	grant.cancel = cancel
	grant.autoInput = requiresAutoApprove
	grant.InFlight = true
	grant.InFlightAction = a.Action
	grant.YieldingToUser = false
	target := grant.App
	be := s.backendForGrant(grant)
	isolated := grant.VirtualDesktop
	mode := grant.ExecutionMode
	yieldToUser := grant.YieldToUser
	epoch := grantEpoch{grant, grant.generation}
	s.mu.Unlock()
	s.notifyStateChanged()
	defer func() {
		cancel()
		s.mu.Lock()
		grant.cancel = nil
		grant.autoInput = false
		grant.InFlight = false
		grant.InFlightAction = ""
		grant.YieldingToUser = false
		s.mu.Unlock()
		s.notifyStateChanged()
	}()
	if err := s.aliveWithBackend(op, be, target); err != nil {
		return err
	}
	latest, err := be.Inspect(op, target, a.WindowID, false)
	if err != nil {
		return err
	}
	actual, ok := snapshotWindow(latest, a.WindowID)
	if !ok || actual.Bounds.Width != window.Bounds.Width || actual.Bounds.Height != window.Bounds.Height {
		s.dropObservationForEpoch(scope, epoch, a.ObservationID)
		return errors.New("window_resized_or_closed")
	}
	var element Element
	if err := resolveActionCoordinates(&a, observation); err != nil {
		return err
	}
	if a.ElementID > 0 {
		element, err = revalidateElement(&a, observation, actual, latest.Elements)
		if err != nil {
			if err.Error() == "element_changed_requires_observation" {
				s.dropObservationForEpoch(scope, epoch, a.ObservationID)
			}
			return err
		}
	} else if !a.PointProvided && strings.TrimSpace(a.Target) != "" {
		loc, gErr := s.groundTargetLive(op, be, target, actual, latest.Elements, a.Target, a.Refine)
		if gErr != nil {
			return gErr
		}
		if !loc.Found {
			return errors.New("grounding_target_not_found")
		}
		a.X = loc.X
		a.Y = loc.Y
		a.PointProvided = true
	}
	if a.Action == "type" && strings.TrimSpace(a.ImagePath) != "" {
		resolvedImg, rErr := ResolvePasteImagePathForScope(scope, a.ImagePath)
		if rErr != nil {
			return rErr
		}
		a.ImagePath = resolvedImg
		a.Paste = true
	}
	window = actual
	// On macOS, attached Open/Save AXSheets can overhang the host window bounds
	// and platform_darwin.m independently validates point ownership against them.
	// Linux/Windows backends must keep strict window.Bounds confinement.
	allowAttachedElement := runtime.GOOS == "darwin" && a.ElementID > 0 && element.Source != "ocr"
	if (!allowAttachedElement && !pointIn(a.X, a.Y, window.Bounds)) || (a.Action == "drag" && !pointIn(a.EndX, a.EndY, window.Bounds)) {
		return errors.New("input_outside_window")
	}
	if err := op.Err(); err != nil {
		return err
	}
	markUncertain := func() {
		s.clearObservationsForEpoch(scope, epoch)
		if receipt != nil {
			receipt.InputStatus = "uncertain"
			receipt.ObservationStatus = "not_attempted"
		}
	}
	tier, fallbackReason, err := s.dispatchAction(op, scope, epoch, be, isolated, target, window, a, element, mode, yieldToUser, markUncertain)
	if err != nil {
		if errors.Is(err, errBackgroundRequiresForeground) || errors.Is(err, errBackgroundActionUnsupported) {
			s.mu.Lock()
			if epoch.matches(s.grants[scope]) && grant.ExecutionMode == ExecutionModeBackground {
				grant.BlockedAction = a.Action
			}
			s.mu.Unlock()
			s.notifyStateChanged()
		}
		return err
	}
	dispatchDoneAt := s.now()
	s.mu.Lock()
	if epoch.matches(s.grants[scope]) {
		clear(grant.observations)
		grant.BlockedAction = ""
		grant.LastAction = a.Action
		grant.LastActionAt = dispatchDoneAt.UnixMilli()
		grant.LastDispatchTier = tier
	}
	s.mu.Unlock()
	if tier == DispatchTierForeground {
		s.emitActionFeedback(buildActionFeedback(ActionFeedbackDispatched, tier, scope, target, window, a, element))
	}
	if receipt != nil {
		receipt.InputStatus = "dispatched"
		receipt.DispatchTier = tier
		receipt.FallbackReason = fallbackReason
		receipt.ObservationStatus = "unavailable"
		if err := sleepContext(op, s.postInputDelay); err != nil {
			receipt.ObservationError = err.Error()
		} else if snapshot, err := s.observePostAction(op, scope, a.WindowID, opts, &epoch, dispatchDoneAt); err != nil {
			receipt.ObservationError = err.Error()
		} else {
			receipt.ObservationStatus = "observed"
			receipt.Snapshot = &snapshot
			receipt.Changed = computeActionChanged(latest, beforeImgDigest, snapshot)
			receipt.Diff = computeObservationDiff(latest, snapshot)
		}
	}
	return nil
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
	if a.ElementID <= 0 || element.Secure || element.Disabled || element.Source == "ocr" {
		return false
	}
	switch a.Action {
	case "click":
		return len(a.Modifiers) == 0 && (a.Button == "" || a.Button == "left") && a.ClickCount <= 1
	case "type":
		if a.Paste || strings.TrimSpace(a.ImagePath) != "" {
			return false
		}
		if strings.ContainsAny(a.Text, "\r\n") && element.Role != "AXTextArea" && element.Role != "ControlType.Document" {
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
	be Backend,
	isolated bool,
	target App,
	window Window,
	a Action,
	element Element,
	mode ExecutionMode,
	yieldToUser bool,
	markUncertain func(),
) (string, string, error) {
	if isolated {
		// Isolated virtual desktops never touch the host pointer, focus, or windows.
		return s.dispatchBackgroundOnly(op, be, true, target, window, a, element, markUncertain)
	}
	if mode == "" {
		mode = ExecutionModeAuto
	}
	switch mode {
	case ExecutionModeBackground:
		return s.dispatchBackgroundOnly(op, be, false, target, window, a, element, markUncertain)
	case ExecutionModeForeground:
		return s.dispatchForeground(op, scope, epoch, be, target, window, a, element, yieldToUser, "", markUncertain)
	default:
		return s.dispatchAuto(op, scope, epoch, be, target, window, a, element, yieldToUser, markUncertain)
	}
}

func (s *Service) dispatchBackgroundOnly(
	op context.Context,
	be Backend,
	isolated bool,
	target App,
	window Window,
	a Action,
	element Element,
	markUncertain func(),
) (string, string, error) {
	if isolated && a.Action == "type" && strings.TrimSpace(a.ImagePath) != "" {
		return "", "", errors.New("clipboard_image_paste_unsupported_on_platform")
	}
	if !isolated && (a.Action == "focus" || a.Action == "drag" || a.Action == "move") {
		return "", "", errBackgroundActionUnsupported
	}
	if !isolated && a.Action == "type" && (a.Paste || strings.TrimSpace(a.ImagePath) != "") {
		return "", "", errBackgroundRequiresForeground
	}
	if isSemanticCandidate(a, element) {
		if sem, ok := be.(SemanticBackend); ok {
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
	bg, ok := be.(BackgroundBackend)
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
	be Backend,
	target App,
	window Window,
	a Action,
	element Element,
	yieldToUser bool,
	markUncertain func(),
) (string, string, error) {
	var fallbackReason string
	if isSemanticCandidate(a, element) {
		if sem, ok := be.(SemanticBackend); ok {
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
		if bg, ok := be.(BackgroundBackend); ok {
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
	return s.dispatchForeground(op, scope, epoch, be, target, window, a, element, yieldToUser, fallbackReason, markUncertain)
}

func (s *Service) dispatchForeground(
	op context.Context,
	scope Scope,
	epoch grantEpoch,
	be Backend,
	target App,
	window Window,
	a Action,
	element Element,
	yieldToUser bool,
	fallbackReason string,
	markUncertain func(),
) (string, string, error) {
	if yieldToUser {
		if err := s.waitForUserIdle(op, scope, epoch, be); err != nil {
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
	s.emitActionFeedback(buildActionFeedback(ActionFeedbackBeforeForeground, DispatchTierForeground, scope, target, window, a, element))
	markUncertain()
	err := s.sendInput(op, be, target, window, a, element, yieldToUser)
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
	changed := false
	if grant := s.grants[scope]; epoch.matches(grant) && grant.YieldingToUser != yielding {
		grant.YieldingToUser = yielding
		changed = true
	}
	s.mu.Unlock()
	if changed {
		s.notifyStateChanged()
	}
}

// waitForUserIdle politely pauses foreground input while the user is actively
// typing or moving the mouse. Events generated by Hoxi's own previous synthetic
// foreground action are excluded so consecutive AI actions do not stall on
// themselves.
func (s *Service) waitForUserIdle(op context.Context, scope Scope, epoch grantEpoch, be Backend) error {
	idleBackend, ok := be.(UserIdleBackend)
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
			if !lastInputAt.After(lastSynthetic.Add(syntheticInputSlack)) && !s.cursorMovedAwayFromSynthetic(op) {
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

func (s *Service) sendInput(op context.Context, be Backend, target App, window Window, a Action, element Element, yieldToUser bool) error {
	cursorAnchored := false
	verifyFocus := func(valueMayChange bool) error {
		if yieldToUser && cursorAnchored && s.cursorMovedAwayFromSynthetic(op) {
			return ErrUserActiveDeferred
		}
		if a.Action != "type" || a.ElementID == 0 || element.Source == "ocr" {
			return op.Err()
		}
		snapshot, err := be.Inspect(op, target, window.ID, false)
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
		if err := be.Input(op, target, window, clickAction); err != nil {
			return fmt.Errorf("computer_input: %w", err)
		}
		s.recordSyntheticForeground()
		s.recordSyntheticCursor(window.Bounds.X+a.X, window.Bounds.Y+a.Y, true)
		cursorAnchored = true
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
			if err := be.Input(op, target, window, clearAction); err != nil {
				return fmt.Errorf("computer_input: %w", err)
			}
			s.recordSyntheticForeground()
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
		if err := be.Input(op, target, window, typeAction); err != nil {
			return fmt.Errorf("computer_input: %w", err)
		}
		s.recordSyntheticForeground()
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
		if err := be.Input(op, target, window, keyAction); err != nil {
			return fmt.Errorf("computer_input: %w", err)
		}
	} else {
		if a.Action == "type" {
			a.Clear = false
		}
		if err := be.Input(op, target, window, a); err != nil {
			return fmt.Errorf("computer_input: %w", err)
		}
		switch a.Action {
		case "click", "move", "scroll":
			s.recordSyntheticCursor(window.Bounds.X+a.X, window.Bounds.Y+a.Y, true)
		case "drag":
			s.recordSyntheticCursor(window.Bounds.X+a.EndX, window.Bounds.Y+a.EndY, true)
		default:
			if !cursorAnchored {
				s.recordSyntheticCursor(0, 0, false)
			}
		}
	}
	return nil
}
