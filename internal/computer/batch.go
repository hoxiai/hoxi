package computer

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"time"
)

const MaxBatchSteps = 8

// BatchReceipt reports the outcome of a speculative multi-step desktop action
// batch. Execution stops immediately on the first failed step and returns a
// fresh observation of the live UI so the caller never retries blindly.
type BatchReceipt struct {
	InputStatus       string           `json:"inputStatus"`
	CompletedSteps    int              `json:"completedSteps"`
	TotalSteps        int              `json:"totalSteps"`
	FailedStep        int              `json:"failedStep,omitempty"`
	FailedError       string           `json:"failedError,omitempty"`
	StepTiers         []string         `json:"stepTiers,omitempty"`
	Changed           *bool            `json:"changed,omitempty"`
	Diff              *ObservationDiff `json:"diff,omitempty"`
	ObservationStatus string           `json:"observationStatus"`
	ObservationError  string           `json:"observationError,omitempty"`
	Snapshot          *Snapshot        `json:"-"`
}

// ValidateBatch validates a bounded sequence of concrete desktop input steps.
func ValidateBatch(observationID, windowID string, steps []Action) error {
	if len(observationID) != 32 || windowID == "" || len(windowID) > 64 {
		return errors.New("fresh_observation_and_window_required")
	}
	if len(steps) == 0 || len(steps) > MaxBatchSteps {
		return errors.New("invalid_batch_steps")
	}
	for i := range steps {
		step := steps[i]
		if step.ObservationID == "" {
			step.ObservationID = observationID
		}
		if step.WindowID == "" {
			step.WindowID = windowID
		}
		if step.WindowID != windowID {
			return errors.New("window_not_in_observation")
		}
		if err := ValidateAction(step); err != nil {
			return fmt.Errorf("batch_step_%d: %w", i+1, err)
		}
	}
	return nil
}

// ExecuteBatch runs up to MaxBatchSteps input actions under a single observation
// and approval, revalidating each targeted element against the live AX tree
// before every step and stopping immediately if the UI diverges unexpectedly.
func (s *Service) ExecuteBatch(
	ctx context.Context,
	scope Scope,
	observationID, windowID string,
	steps []Action,
	opts ObserveOptions,
	requiresAutoApprove bool,
) (BatchReceipt, error) {
	if err := ValidateBatch(observationID, windowID, steps); err != nil {
		return BatchReceipt{}, err
	}
	select {
	case s.operation <- struct{}{}:
		defer func() { <-s.operation }()
	case <-ctx.Done():
		return BatchReceipt{}, ctx.Err()
	}

	s.mu.Lock()
	grant := s.grants[scope]
	if grant == nil || grant.Paused {
		s.mu.Unlock()
		return BatchReceipt{}, errors.New("observation_expired_or_permission_changed")
	}
	if requiresAutoApprove && !grant.AutoApprove {
		s.mu.Unlock()
		return BatchReceipt{}, errors.New("continuous_input_disabled")
	}
	obs, ok := grant.observations[observationID]
	if !ok || s.now().Sub(obs.at) > 5*time.Minute {
		s.mu.Unlock()
		return BatchReceipt{}, errors.New("observation_expired_or_permission_changed")
	}
	if obs.window.ID != windowID {
		s.mu.Unlock()
		return BatchReceipt{}, errors.New("window_not_in_observation")
	}
	beforeImgDigest := obs.imageDigest
	op, cancel := context.WithCancel(ctx)
	grant.cancel = cancel
	grant.autoInput = requiresAutoApprove
	grant.InFlight = true
	grant.InFlightAction = "batch"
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

	receipt := BatchReceipt{
		InputStatus:       "failed",
		TotalSteps:        len(steps),
		StepTiers:         make([]string, 0, len(steps)),
		ObservationStatus: "unavailable",
	}

	if err := s.aliveWithBackend(op, be, target); err != nil {
		return receipt, err
	}
	initialLive, err := be.Inspect(op, target, windowID, false)
	if err != nil {
		return receipt, err
	}

	var stepErr error
	var lastDispatchAt = s.now()
	for idx, rawStep := range steps {
		if err := op.Err(); err != nil {
			stepErr = err
			receipt.FailedStep = idx + 1
			receipt.FailedError = err.Error()
			break
		}
		step := rawStep
		step.ObservationID = observationID
		step.WindowID = windowID
		if step.Action == "type" && strings.TrimSpace(step.ImagePath) != "" {
			resolvedImg, rErr := ResolvePasteImagePathForScope(scope, step.ImagePath)
			if rErr != nil {
				stepErr = rErr
				receipt.FailedStep = idx + 1
				receipt.FailedError = rErr.Error()
				break
			}
			step.ImagePath = resolvedImg
			step.Paste = true
		}
		if err := resolveActionCoordinates(&step, obs); err != nil {
			stepErr = err
			receipt.FailedStep = idx + 1
			receipt.FailedError = err.Error()
			break
		}

		latest := initialLive
		if idx > 0 {
			if err := s.aliveWithBackend(op, be, target); err != nil {
				stepErr = err
				receipt.FailedStep = idx + 1
				receipt.FailedError = err.Error()
				break
			}
			latest, err = be.Inspect(op, target, windowID, false)
			if err != nil {
				stepErr = err
				receipt.FailedStep = idx + 1
				receipt.FailedError = err.Error()
				break
			}
		}
		actual, ok := snapshotWindow(latest, windowID)
		if !ok || actual.Bounds.Width != obs.window.Bounds.Width || actual.Bounds.Height != obs.window.Bounds.Height {
			if receipt.CompletedSteps == 0 {
				s.dropObservationForEpoch(scope, epoch, observationID)
			}
			stepErr = errors.New("window_resized_or_closed")
			receipt.FailedStep = idx + 1
			receipt.FailedError = stepErr.Error()
			break
		}
		var element Element
		if step.ElementID > 0 {
			element, err = revalidateElement(&step, obs, actual, latest.Elements)
			if err != nil {
				if receipt.CompletedSteps == 0 && err.Error() == "element_changed_requires_observation" {
					s.dropObservationForEpoch(scope, epoch, observationID)
				}
				stepErr = err
				receipt.FailedStep = idx + 1
				receipt.FailedError = err.Error()
				break
			}
		} else if !step.PointProvided && strings.TrimSpace(step.Target) != "" {
			loc, gErr := s.groundTargetLive(op, be, target, actual, latest.Elements, step.Target, step.Refine)
			if gErr != nil {
				stepErr = gErr
				receipt.FailedStep = idx + 1
				receipt.FailedError = gErr.Error()
				break
			}
			if !loc.Found {
				stepErr = errors.New("grounding_target_not_found")
				receipt.FailedStep = idx + 1
				receipt.FailedError = stepErr.Error()
				break
			}
			step.X = loc.X
			step.Y = loc.Y
			step.PointProvided = true
		}
		allowAttachedElement := runtime.GOOS == "darwin" && step.ElementID > 0 && element.Source != "ocr"
		if (!allowAttachedElement && !pointIn(step.X, step.Y, actual.Bounds)) || (step.Action == "drag" && !pointIn(step.EndX, step.EndY, actual.Bounds)) {
			stepErr = errors.New("input_outside_window")
			receipt.FailedStep = idx + 1
			receipt.FailedError = stepErr.Error()
			break
		}

		uncertain := false
		markUncertain := func() {
			uncertain = true
			s.clearObservationsForEpoch(scope, epoch)
		}
		tier, _, dErr := s.dispatchAction(op, scope, epoch, be, isolated, target, actual, step, element, mode, yieldToUser, markUncertain)
		if dErr != nil {
			if errors.Is(dErr, errBackgroundRequiresForeground) || errors.Is(dErr, errBackgroundActionUnsupported) {
				s.mu.Lock()
				if epoch.matches(s.grants[scope]) && grant.ExecutionMode == ExecutionModeBackground {
					grant.BlockedAction = step.Action
				}
				s.mu.Unlock()
				s.notifyStateChanged()
			}
			stepErr = dErr
			receipt.FailedStep = idx + 1
			receipt.FailedError = dErr.Error()
			if uncertain || receipt.CompletedSteps > 0 {
				receipt.InputStatus = "uncertain"
			}
			break
		}
		receipt.CompletedSteps++
		receipt.StepTiers = append(receipt.StepTiers, tier)
		lastDispatchAt = s.now()
		s.mu.Lock()
		if epoch.matches(s.grants[scope]) {
			clear(grant.observations)
			grant.BlockedAction = ""
			grant.LastAction = step.Action
			grant.LastActionAt = lastDispatchAt.UnixMilli()
			grant.LastDispatchTier = tier
		}
		s.mu.Unlock()
		if tier == DispatchTierForeground {
			s.emitActionFeedback(buildActionFeedback(ActionFeedbackDispatched, tier, scope, target, actual, step, element))
		}
		if idx+1 < len(steps) {
			if err := sleepContext(op, s.stepDelay); err != nil {
				stepErr = err
				receipt.FailedStep = idx + 2
				receipt.FailedError = err.Error()
				receipt.InputStatus = "uncertain"
				break
			}
		}
	}

	if stepErr == nil {
		receipt.InputStatus = "dispatched"
	} else if receipt.CompletedSteps > 0 {
		receipt.InputStatus = "uncertain"
	}

	if stepErr != nil && receipt.CompletedSteps == 0 && receipt.InputStatus != "uncertain" {
		return receipt, stepErr
	}

	if err := sleepContext(op, s.postInputDelay); err != nil {
		receipt.ObservationError = err.Error()
	} else if snapshot, err := s.observePostAction(op, scope, windowID, opts, &epoch, lastDispatchAt); err != nil {
		receipt.ObservationError = err.Error()
	} else {
		receipt.ObservationStatus = "observed"
		receipt.Snapshot = &snapshot
		receipt.Changed = computeActionChanged(initialLive, beforeImgDigest, snapshot)
		receipt.Diff = computeObservationDiff(initialLive, snapshot)
	}

	return receipt, nil
}
